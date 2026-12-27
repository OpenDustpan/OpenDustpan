package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var _ audit.ChainStore = (*Store)(nil)

// ChainRecord implements audit.ChainStore. A missing row reads as the chain
// on.
func (s *Store) ChainRecord(ctx context.Context) (audit.ChainRecord, error) {
	return readChainRecord(ctx, s.queries)
}

// SwapChainRecord implements audit.ChainStore. The swap of a restore copies the
// record into the restored schema. So the transaction holds the swap lock in
// shared form, and it takes the lock before a statement names a table of the
// live schema. A write that got the lock first commits before the copy, and the
// copy keeps it. A write that comes later waits for the swap, and then compares
// with the record of the restored schema. The transaction takes no other lock
// before the swap lock, so it cannot deadlock with the swap.
func (s *Store) SwapChainRecord(ctx context.Context, old, next audit.ChainRecord) error {
	return s.inSwapSharedTx(ctx, func(q *db.Queries) error {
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
// The transaction takes the advisory lock of the server audit scope first,
// before the row of the record. AppendServer and the swap of a restore (swapTx)
// take that lock first too, and the swap takes the swap lock after it. So
// concurrent approvals wait for each other, and an approval and a swap never
// overlap. The approval does not need the swap lock. Never take the swap lock
// before the advisory lock here: the swap takes them in the other order, so
// each of the two could hold the lock that the other one waits for.
func (s *Store) ApproveChainChange(
	ctx context.Context, e audit.Entry, started audit.ChainChange, fixed durable.StartRequest, retryKey string,
) (durable.Operation, error) {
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

	err := runServerAuditTx(ctx, s.inMinimumTx, func(tx serverAuditTx) error {
		if err := markChainApproval(ctx, tx.q, started, e.At); err != nil {
			return err
		}

		op, err := startChainApprovalOp(ctx, tx.q, fixed, retry)
		if err != nil {
			return err
		}

		if _, err := appendServerEntry(ctx, tx, e); err != nil {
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
// approval, as audit.ApproveWait decides. The read locks the row, so a
// withdrawal waits for this transaction and then loses its swap.
func markChainApproval(ctx context.Context, q *db.Queries, started audit.ChainChange, at time.Time) error {
	rec, err := lockChainRecord(ctx, q)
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

	op, created, err := startOperation(ctx, q, fixed)
	if err != nil {
		return durable.Operation{}, err
	}

	if created {
		return op, nil
	}

	if !op.State.Terminal() {
		return durable.Operation{}, audit.ErrChainMigrating
	}

	op, created, err = startOperation(ctx, q, retry)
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
	return s.appendChainMarker(ctx, fence, e, audit.ChainStateOn, func(tx lockedTx, e audit.Entry) error {
		var digest audit.Digest

		add := func(row db.AuditEntry) error {
			entry, err := fromAuditRow(&row)
			if err != nil {
				return err
			}

			digest.Add(entry, row.Changes.String)

			return nil
		}
		if err := walkScope(ctx, tx.Queries(), e.Namespace, add); err != nil {
			return err
		}

		e.Changes = audit.StartChanges(&digest)

		return insertAuditEntry(ctx, tx, e, hashStart)
	})
}

// EndChain implements audit.ChainStore.
func (s *Store) EndChain(ctx context.Context, fence namespace.Fence, e audit.Entry) (bool, error) {
	return s.appendChainMarker(ctx, fence, e, audit.ChainStateOff, func(tx lockedTx, e audit.Entry) error {
		return insertAuditEntry(ctx, tx, e, hashLink)
	})
}

// LastEntry implements audit.ChainStore.
func (s *Store) LastEntry(ctx context.Context, scope namespace.Name) (audit.Entry, bool, error) {
	var none audit.Entry

	last, err := lastEntry(ctx, s.queries, scope)
	if err != nil || last == nil {
		return none, false, err
	}

	return *last, true, nil
}

// appendChainMarker validates e and runs insert in one transaction with the
// check of fence, unless the scope holds no entry or its last entry already
// agrees with state. It reports whether it ran insert. A namespace fence
// locks the namespace row, as Append does, so a concurrent marker reads the
// new last entry. A fence of the server scope checks nothing, and takes the
// advisory lock of the server scope instead, as AppendServer does.
func (s *Store) appendChainMarker(
	ctx context.Context, fence namespace.Fence, e audit.Entry, state audit.ChainState,
	insert func(tx lockedTx, e audit.Entry) error,
) (bool, error) {
	if err := e.Validate(); err != nil {
		return false, fmt.Errorf("audit entry: %w", err)
	}

	if e.Namespace != fence.Namespace {
		return false, fmt.Errorf("%w: entry names %q, fence names %q",
			audit.ErrInvalidEntry, e.Namespace, fence.Namespace)
	}

	var wrote bool

	run := func(tx lockedTx) error {
		last, err := lastEntry(ctx, tx.Queries(), e.Namespace)
		if err != nil {
			return err
		}

		if audit.MarkerDone(last, state) {
			return nil
		}

		wrote = true

		return insert(tx, e)
	}

	var err error
	if fence.Namespace == audit.ServerScope {
		err = runServerAuditTx(ctx, s.inMinimumTx, func(tx serverAuditTx) error {
			return run(tx)
		})
	} else {
		err = s.inMinimumFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
			return run(locked)
		})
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
	if errors.Is(err, pgx.ErrNoRows) {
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

// chainReader is the read side of the chain check. *db.Queries reads the
// live log, and stagedChainReader reads the log of a staging schema.
type chainReader interface {
	MinAuditSequence(ctx context.Context, scope string) (int64, error)
	LastAuditChainStartSequence(ctx context.Context, scope string) (int64, error)
	ListAuditChainPage(ctx context.Context, arg db.ListAuditChainPageParams) ([]db.AuditEntry, error)
}

// walkScope calls fn for each entry of scope in q in order of sequence, in
// pages of audit.CheckPageSize. fn reports a row it refuses, for example an
// entry with a partial agent block that no validated write could store.
func walkScope(ctx context.Context, q chainReader, scope namespace.Name, fn func(row db.AuditEntry) error) error {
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
	if errors.Is(err, pgx.ErrNoRows) {
		return audit.ChainRecord{}, fmt.Errorf("read audit chain state: %w", audit.ErrChainStateMissing)
	}

	if err != nil {
		return audit.ChainRecord{}, fmt.Errorf("read audit chain state: %w", err)
	}

	return audit.ChainRecord{
		ChangedAt:          codec.FromMillis(row.ChangedAtMs),
		ChangedBy:          row.ChangedBy,
		State:              audit.ChainState(row.State),
		Pending:            row.Pending,
		EnteredMaintenance: row.EnteredMaintenance,
		MigratingAt:        codec.FromOptionalMillis(row.MigratingAtMs),
		LogReplaced:        row.LogReplaced,
	}, nil
}

// lockChainRecord reads the record of the chain in q and locks its row until the
// end of the transaction.
func lockChainRecord(ctx context.Context, q *db.Queries) (audit.ChainRecord, error) {
	if _, err := q.LockAuditChainState(ctx); errors.Is(err, pgx.ErrNoRows) {
		return audit.ChainRecord{}, fmt.Errorf("lock audit chain state: %w", audit.ErrChainStateMissing)
	} else if err != nil {
		return audit.ChainRecord{}, fmt.Errorf("lock audit chain state: %w", err)
	}

	return readChainRecord(ctx, q)
}

// swapChainRecord stores next in q when the stored record is still old. The
// statement compares every column, so it needs no version column: a record
// that changed and changed back is the record that the caller decided from.
func swapChainRecord(ctx context.Context, q *db.Queries, old, next audit.ChainRecord) error {
	n, err := q.SwapAuditChainState(ctx, db.SwapAuditChainStateParams{
		State:                 string(next.State),
		ChangedAtMs:           codec.Millis(next.ChangedAt),
		ChangedBy:             next.ChangedBy,
		Pending:               next.Pending,
		EnteredMaintenance:    next.EnteredMaintenance,
		MigratingAtMs:         codec.OptionalMillis(next.MigratingAt),
		LogReplaced:           next.LogReplaced,
		OldState:              string(old.State),
		OldChangedAtMs:        codec.Millis(old.ChangedAt),
		OldChangedBy:          old.ChangedBy,
		OldPending:            old.Pending,
		OldEnteredMaintenance: old.EnteredMaintenance,
		OldMigratingAtMs:      codec.OptionalMillis(old.MigratingAt),
		OldLogReplaced:        old.LogReplaced,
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
