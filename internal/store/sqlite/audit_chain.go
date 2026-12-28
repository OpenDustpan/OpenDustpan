package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var _ audit.ChainStore = (*Store)(nil)

// ChainRecord implements audit.ChainStore. A missing row reads as the chain
// on.
func (s *Store) ChainRecord(ctx context.Context) (audit.ChainRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return readChainRecord(ctx, s.queries)
}

// SwapChainRecord implements audit.ChainStore.
func (s *Store) SwapChainRecord(ctx context.Context, old, next audit.ChainRecord) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inMinimumTx(ctx, func(q *db.Queries) error {
		return swapChainRecord(ctx, q, old, next)
	})
}

// ApproveChainChange appends the approval entry e and starts the migration
// operation of fixed in one transaction, so only the approval whose start
// wins leaves an entry. It reads the waiting change and the runnable
// operations of the kind in the same transaction as the start: a late
// approval after the migration cleared the wait answers ErrNoChainChange,
// and a second approval while one operation can run answers
// ErrChainMigrating, both without an entry. It marks the wait with the time
// of e, so a withdrawal of the wait that read the record before loses its
// swap, and an approval after a withdrawal finds no wait. When the fixed key
// already names an ended operation, it starts the operation of retryKey instead, so
// an approval after a failed migration writes one entry for its new
// operation. A failed start changes nothing. The migration step runs only
// after the transaction commits, so it never runs before the entry exists.
// The write lock of the transaction orders concurrent approvals.
func (s *Store) ApproveChainChange(
	ctx context.Context, e audit.Entry, started audit.ChainChange, fixed durable.StartRequest, retryKey string,
) (durable.Operation, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if err := validServerEntry(e); err != nil {
		return durable.Operation{}, err
	}

	if err := fixed.Validate(); err != nil {
		return durable.Operation{}, err
	}

	retry := fixed
	retry.Key = retryKey

	if err := retry.Validate(); err != nil {
		return durable.Operation{}, err
	}

	var out durable.Operation

	err := s.inMinimumTx(ctx, func(q *db.Queries) error {
		if err := markChainApproval(ctx, q, started, e.At); err != nil {
			return err
		}

		op, err := startChainApprovalOp(ctx, q, fixed, retry)
		if err != nil {
			return err
		}

		if _, err := appendAuditEntry(ctx, q, e); err != nil {
			return err
		}

		out = op

		return nil
	})
	if err != nil {
		return durable.Operation{}, err
	}

	return out, nil
}

// markChainApproval marks the waiting change in q with the time at of its
// approval, as audit.ApproveWait decides. The write lock of the transaction
// keeps the record as it was read.
func markChainApproval(ctx context.Context, q *db.Queries, started audit.ChainChange, at time.Time) error {
	rec, err := readChainRecord(ctx, q)
	if err != nil {
		return err
	}

	next, err := audit.ApproveWait(rec, started, at)
	if err != nil {
		return err
	}

	return swapChainRecord(ctx, q, rec, next)
}

// startChainApprovalOp starts the migration operation of fixed in q, or of
// retry when fixed already names an ended operation. It answers
// audit.ErrChainMigrating while one operation of the kind can run, or when
// the fixed operation still runs.
func startChainApprovalOp(
	ctx context.Context, q *db.Queries, fixed, retry durable.StartRequest,
) (durable.Operation, error) {
	running, err := q.CountRunnableDurableOperations(ctx, string(fixed.Kind))
	if err != nil {
		return durable.Operation{}, fmt.Errorf("count runnable durable operations: %w", err)
	}

	if running > 0 {
		return durable.Operation{}, audit.ErrChainMigrating
	}

	op, created, err := startDurable(ctx, q, fixed)
	if err != nil {
		return durable.Operation{}, err
	}

	if created {
		return op, nil
	}

	if !op.State.Terminal() {
		return durable.Operation{}, audit.ErrChainMigrating
	}

	op, created, err = startDurable(ctx, q, retry)
	if err != nil {
		return durable.Operation{}, err
	}

	if !created {
		return durable.Operation{}, audit.ErrChainMigrating
	}

	return op, nil
}

// StartChain implements audit.ChainStore: it reads the earlier entries of
// the scope for the digest and appends the start entry in the same
// transaction, so no append lands in between.
func (s *Store) StartChain(ctx context.Context, fence namespace.Fence, e audit.Entry) (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.appendChainMarker(ctx, fence, e, audit.ChainStateOn, func(q *db.Queries, e audit.Entry) error {
		var digest audit.Digest

		add := func(row db.AuditEntry) error {
			entry, err := fromAuditRow(&row)
			if err != nil {
				return err
			}

			digest.Add(entry, row.Changes.String)

			return nil
		}
		if err := walkScope(ctx, q, e.Namespace, add); err != nil {
			return err
		}

		e.Changes = audit.StartChanges(&digest)

		return insertAuditEntry(ctx, q, e, hashStart)
	})
}

// EndChain implements audit.ChainStore.
func (s *Store) EndChain(ctx context.Context, fence namespace.Fence, e audit.Entry) (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.appendChainMarker(ctx, fence, e, audit.ChainStateOff, func(q *db.Queries, e audit.Entry) error {
		return insertAuditEntry(ctx, q, e, hashLink)
	})
}

// LastEntry implements audit.ChainStore.
func (s *Store) LastEntry(ctx context.Context, scope namespace.Name) (audit.Entry, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var none audit.Entry

	last, err := lastEntry(ctx, s.queries, scope)
	if err != nil || last == nil {
		return none, false, err
	}

	return *last, true, nil
}

// appendChainMarker validates e and runs insert in one transaction with the
// check of fence, unless the scope holds no entry or its last entry already
// agrees with state. It reports whether it ran insert. The write lock of
// the transaction orders concurrent markers. A fence of the server scope
// checks nothing.
func (s *Store) appendChainMarker(
	ctx context.Context, fence namespace.Fence, e audit.Entry, state audit.ChainState,
	insert func(q *db.Queries, e audit.Entry) error,
) (bool, error) {
	if err := e.Validate(); err != nil {
		return false, fmt.Errorf("audit entry: %w", err)
	}

	if e.Namespace != fence.Namespace {
		return false, fmt.Errorf("%w: entry names %q, fence names %q",
			audit.ErrInvalidEntry, e.Namespace, fence.Namespace)
	}

	var wrote bool

	run := func(q *db.Queries) error {
		last, err := lastEntry(ctx, q, e.Namespace)
		if err != nil {
			return err
		}

		if audit.MarkerDone(last, state) {
			return nil
		}

		wrote = true

		return insert(q, e)
	}

	var err error
	if fence.Namespace == audit.ServerScope {
		err = s.inMinimumTx(ctx, run)
	} else {
		err = s.inMinimumFencedTx(ctx, fence, run)
	}

	if err != nil {
		return false, err
	}

	return wrote, nil
}

// lastEntry answers the entry with the highest sequence of scope in q, or
// nil when the scope holds none.
func lastEntry(ctx context.Context, q *db.Queries, scope namespace.Name) (*audit.Entry, error) {
	row, err := q.LastAuditEntry(ctx, scope.String())
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil //nolint:nilnil // A scope without entries has no last entry.
	}

	if err != nil {
		return nil, fmt.Errorf("read last audit entry: %w", err)
	}

	e, err := fromAuditRow(&row)
	if err != nil {
		return nil, err
	}

	return &e, nil
}

// walkScope calls fn for each entry of scope in q in order of sequence, in
// pages of audit.CheckPageSize. fn reports a row it refuses, for example an
// entry with a partial agent block that no validated write could store.
func walkScope(ctx context.Context, q *db.Queries, scope namespace.Name, fn func(row db.AuditEntry) error) error {
	var after int64

	for {
		rows, err := q.ListAuditChainPage(ctx, db.ListAuditChainPageParams{
			Namespace: scope.String(),
			Sequence:  after,
			Limit:     audit.CheckPageSize,
		})
		if err != nil {
			return fmt.Errorf("select audit chain: %w", err)
		}

		for i := range rows {
			if err := fn(rows[i]); err != nil {
				return err
			}

			after = rows[i].Sequence
		}

		if len(rows) < audit.CheckPageSize {
			return nil
		}
	}
}

// readChainRecord reads the record of the chain in q. The schema seeds the
// row, so a missing row is audit.ErrChainStateMissing.
func readChainRecord(ctx context.Context, q *db.Queries) (audit.ChainRecord, error) {
	row, err := q.GetAuditChainState(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return audit.ChainRecord{}, fmt.Errorf("read audit chain state: %w", audit.ErrChainStateMissing)
	}

	if err != nil {
		return audit.ChainRecord{}, fmt.Errorf("read audit chain state: %w", err)
	}

	return audit.ChainRecord{
		ChangedAt:          codec.FromMillis(row.ChangedAtMs),
		ChangedBy:          row.ChangedBy,
		State:              audit.ChainState(row.State),
		Pending:            row.Pending != 0,
		EnteredMaintenance: row.EnteredMaintenance != 0,
		MigratingAt:        codec.FromOptionalMillis(row.MigratingAtMs),
		LogReplaced:        row.LogReplaced != 0,
	}, nil
}

// swapChainRecord stores next in q when the stored record is still old. The
// statement compares every column, so it needs no version column: a record
// that changed and changed back is the record that the caller decided from.
func swapChainRecord(ctx context.Context, q *db.Queries, old, next audit.ChainRecord) error {
	n, err := q.SwapAuditChainState(ctx, db.SwapAuditChainStateParams{
		State:                 string(next.State),
		ChangedAtMs:           codec.Millis(next.ChangedAt),
		ChangedBy:             next.ChangedBy,
		Pending:               codec.Flag(next.Pending),
		EnteredMaintenance:    codec.Flag(next.EnteredMaintenance),
		MigratingAtMs:         codec.OptionalMillis(next.MigratingAt),
		LogReplaced:           codec.Flag(next.LogReplaced),
		OldState:              string(old.State),
		OldChangedAtMs:        codec.Millis(old.ChangedAt),
		OldChangedBy:          old.ChangedBy,
		OldPending:            codec.Flag(old.Pending),
		OldEnteredMaintenance: codec.Flag(old.EnteredMaintenance),
		OldMigratingAtMs:      codec.OptionalMillis(old.MigratingAt),
		OldLogReplaced:        codec.Flag(old.LogReplaced),
	})
	if err != nil {
		return fmt.Errorf("swap audit chain state: %w", err)
	}

	if n == 1 {
		return nil
	}

	if _, err := readChainRecord(ctx, q); err != nil {
		return err
	}

	return audit.ErrChainRecordChanged
}
