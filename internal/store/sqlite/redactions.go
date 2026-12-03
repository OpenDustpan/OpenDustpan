package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

var _ history.RedactionLog = (*Store)(nil)

// AppendRedaction implements history.RedactionLog. It checks the record and the
// names of the targets, then stores the record and one pending shred row for
// each target in one fenced transaction. An item that has a record keeps the
// first one: the call answers history.ErrRedacted with the stored record.
func (s *Store) AppendRedaction(
	ctx context.Context, r history.Redaction, targets []string, fence namespace.Fence,
) (history.Redaction, error) {
	if err := jobstore.CheckNewRedaction(r, targets, fence); err != nil {
		return history.Redaction{}, err
	}

	row, err := jobstore.ToRedactionRow(r)
	if err != nil {
		return history.Redaction{}, err
	}

	r.Targets = jobstore.PendingTargets(targets)

	s.mu.RLock()
	defer s.mu.RUnlock()

	var stored history.Redaction

	err = s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		var insertErr error

		stored, insertErr = insertRedactionTx(ctx, q, row, r)

		return insertErr
	})

	if errors.Is(err, history.ErrRedacted) {
		return stored, err
	}

	if err != nil {
		return history.Redaction{}, err
	}

	return stored, nil
}

// insertRedactionTx stores row and the shred targets of r in the transaction of
// q. When the item of r has a record, it stores nothing and returns that record
// with history.ErrRedacted.
func insertRedactionTx(
	ctx context.Context, q *db.Queries, row jobstore.RedactionRow, r history.Redaction,
) (history.Redaction, error) {
	n, err := q.InsertRedaction(ctx, db.InsertRedactionParams(row))
	if err != nil {
		return history.Redaction{}, fmt.Errorf("insert redaction: %w", err)
	}

	if n == 0 {
		existing, findErr := redactionOfItem(ctx, q, r.Item)
		if findErr != nil {
			return history.Redaction{}, fmt.Errorf("insert redaction: the item has no record and the ID is taken: %w",
				findErr)
		}

		return existing, history.ErrRedacted
	}

	for i := range r.Targets {
		targetErr := q.InsertRedactionTarget(ctx, db.InsertRedactionTargetParams{
			RedactionID: row.ID,
			Ordinal:     int64(i),
			Kind:        jobstore.TargetKind(r.Targets[i].Target),
			Ref:         r.Targets[i].Target,
		})
		if targetErr != nil {
			return history.Redaction{}, fmt.Errorf("insert shred target: %w", targetErr)
		}
	}

	return r, nil
}

var _ jobstore.RedactionTx = (*jobTx)(nil)

// RedactionOfItem implements jobstore.RedactionTx.
func (t *jobTx) RedactionOfItem(ctx context.Context, item history.ItemRef) (history.Redaction, bool, error) {
	r, err := redactionOfItem(ctx, t.q, item)
	if errors.Is(err, history.ErrRedactionNotFound) {
		return r, false, nil
	}

	if err != nil {
		return r, false, err
	}

	return r, true, nil
}

// InsertRedaction implements jobstore.RedactionTx.
func (t *jobTx) InsertRedaction(ctx context.Context, r history.Redaction) error {
	row, err := jobstore.ToRedactionRow(r)
	if err != nil {
		return err
	}

	_, err = insertRedactionTx(ctx, t.q, row, r)

	return err
}

// ShredItemKey implements jobstore.RedactionTx.
func (t *jobTx) ShredItemKey(ctx context.Context, ref secret.ItemRef, at time.Time) error {
	_, err := t.q.ShredItemKey(ctx, db.ShredItemKeyParams{
		ShreddedAtMs: codec.Millis(at), Namespace: ref.Scope.Namespace.String(), ScopeID: ref.Scope.ID,
		Kind: string(ref.Kind), Item: ref.Item,
	})
	if err != nil {
		return fmt.Errorf("shred item key: %w", err)
	}

	return nil
}

// AppendAuditEntry implements jobstore.RedactionTx.
func (t *jobTx) AppendAuditEntry(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	return appendAuditEntry(ctx, t.q, e)
}

// GetRedaction implements history.RedactionLog.
func (s *Store) GetRedaction(
	ctx context.Context, ns namespace.Name, id history.RedactionID,
) (history.Redaction, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var out history.Redaction

	err := s.inReadTx(ctx, func(q *db.Queries) error {
		row, err := q.GetRedaction(ctx, db.GetRedactionParams{ID: string(id), Namespace: ns.String()})
		if errors.Is(err, sql.ErrNoRows) {
			return history.ErrRedactionNotFound
		}

		if err != nil {
			return fmt.Errorf("select redaction: %w", err)
		}

		out, err = redactionWithTargets(ctx, q, jobstore.RedactionRow(row))

		return err
	})
	if err != nil {
		return history.Redaction{}, err
	}

	return out, nil
}

// RedactionOf implements history.RedactionLog.
func (s *Store) RedactionOf(ctx context.Context, item history.ItemRef) (history.Redaction, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var out history.Redaction

	err := s.inReadTx(ctx, func(q *db.Queries) error {
		got, findErr := redactionOfItem(ctx, q, item)
		out = got

		return findErr
	})
	if err != nil {
		return history.Redaction{}, err
	}

	return out, nil
}

// ListRedactions implements history.RedactionLog.
func (s *Store) ListRedactions(
	ctx context.Context, unit history.Unit, after *history.RedactionCursor, limit int,
) ([]history.Redaction, error) {
	if err := unit.Validate(); err != nil {
		return nil, err
	}

	if err := jobstore.CheckRedactionPage(limit); err != nil {
		return nil, fmt.Errorf("list redactions: %w", err)
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	var out []history.Redaction

	err := s.inReadTx(ctx, func(q *db.Queries) error {
		rows, rowsErr := redactionRowsOfUnit(ctx, q, unit, after, limit)
		if rowsErr != nil {
			return rowsErr
		}

		out = make([]history.Redaction, 0, len(rows))

		for i := range rows {
			r, withErr := redactionWithTargets(ctx, q, rows[i])
			if withErr != nil {
				return withErr
			}

			out = append(out, r)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// ListPendingShreds implements history.RedactionLog.
func (s *Store) ListPendingShreds(
	ctx context.Context, after history.RedactionID, limit int,
) ([]history.Redaction, error) {
	if err := jobstore.CheckRedactionPage(limit); err != nil {
		return nil, fmt.Errorf("list pending shreds: %w", err)
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	var out []history.Redaction

	err := s.inReadTx(ctx, func(q *db.Queries) error {
		rows, err := q.ListPendingRedactions(ctx, db.ListPendingRedactionsParams{
			After: string(after), MaxRows: int64(limit),
		})
		if err != nil {
			return fmt.Errorf("select pending redactions: %w", err)
		}

		out = make([]history.Redaction, 0, len(rows))

		for i := range rows {
			r, withErr := redactionWithTargets(ctx, q, jobstore.RedactionRow(rows[i]))
			if withErr != nil {
				return withErr
			}

			out = append(out, r)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// FinishShred implements history.RedactionLog. Only a pending target changes.
func (s *Store) FinishShred(
	ctx context.Context, id history.RedactionID, target string, at time.Time, fence namespace.Fence,
) error {
	if at.IsZero() {
		return fmt.Errorf("%w: a shred needs a time", history.ErrInvalidRedaction)
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		if err := checkShredTarget(ctx, q, id, target, fence.Namespace); err != nil {
			return err
		}

		_, err := q.FinishRedactionTarget(ctx, db.FinishRedactionTargetParams{
			DoneAtMs: codec.Millis(at), RedactionID: string(id), Ref: target,
		})
		if err != nil {
			return fmt.Errorf("finish shred target: %w", err)
		}

		return nil
	})
}

// NoteShredFailure implements history.RedactionLog. Only a pending target
// counts the try.
func (s *Store) NoteShredFailure(ctx context.Context, f history.ShredFailure, fence namespace.Fence) error {
	if f.At.IsZero() {
		return fmt.Errorf("%w: a shred failure needs a time", history.ErrInvalidRedaction)
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		if err := checkShredTarget(ctx, q, f.ID, f.Target, fence.Namespace); err != nil {
			return err
		}

		_, err := q.NoteRedactionTargetFailure(ctx, db.NoteRedactionTargetFailureParams{
			LastError: f.Text, LastTryAtMs: codec.Millis(f.At), RedactionID: string(f.ID), Ref: f.Target,
		})
		if err != nil {
			return fmt.Errorf("note shred failure: %w", err)
		}

		return nil
	})
}

// RequeueShreds implements history.RedactionLog. It runs in the transaction of
// the restore, which holds maintenance mode, so it has no installation state
// check. It checks the fence in that transaction and changes only the targets
// of the records of the namespace of the fence.
func (s *Store) RequeueShreds(ctx context.Context, names []string, fence namespace.Fence) error {
	if slices.Contains(names, "") {
		return fmt.Errorf("%w: a requeued shred target has no name", history.ErrInvalidRedaction)
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inControlFencedTx(ctx, fence, func(q *db.Queries) error {
		for _, name := range names {
			params := db.RequeueRedactionTargetParams{Ref: name, Namespace: fence.Namespace.String()}
			if _, err := q.RequeueRedactionTarget(ctx, params); err != nil {
				return fmt.Errorf("requeue shred target: %w", err)
			}
		}

		return nil
	})
}

// checkShredTarget returns history.ErrRedactionNotFound when no record id
// exists in the namespace ns, and history.ErrTargetNotFound when the record
// has no target named target.
//
// Defense in depth: the fence checks the namespace of the transaction, and this
// lookup scopes the record to the namespace of the fence. Both stay so that a
// record of another namespace is never changed.
func checkShredTarget(
	ctx context.Context, q *db.Queries, id history.RedactionID, target string, ns namespace.Name,
) error {
	_, err := q.GetRedactionInNamespace(ctx, db.GetRedactionInNamespaceParams{ID: string(id), Namespace: ns.String()})
	if errors.Is(err, sql.ErrNoRows) {
		return history.ErrRedactionNotFound
	}

	if err != nil {
		return fmt.Errorf("select redaction: %w", err)
	}

	_, err = q.GetRedactionTargetState(ctx, db.GetRedactionTargetStateParams{RedactionID: string(id), Ref: target})
	if errors.Is(err, sql.ErrNoRows) {
		return history.ErrTargetNotFound
	}

	if err != nil {
		return fmt.Errorf("select shred target: %w", err)
	}

	return nil
}

// redactionOfItem returns the record of item, or history.ErrRedactionNotFound.
func redactionOfItem(ctx context.Context, q *db.Queries, item history.ItemRef) (history.Redaction, error) {
	row, err := q.GetRedactionOfItem(ctx, db.GetRedactionOfItemParams{
		Namespace: item.Unit.Namespace.String(),
		Tool:      item.Unit.Tool,
		UnitID:    item.Unit.ID,
		Kind:      string(item.Kind),
		ItemID:    item.Item,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return history.Redaction{}, history.ErrRedactionNotFound
	}

	if err != nil {
		return history.Redaction{}, fmt.Errorf("select redaction of item: %w", err)
	}

	return redactionWithTargets(ctx, q, jobstore.RedactionRow(row))
}

// redactionRowsOfUnit returns one page of the rows of unit, newest first, after
// the cursor when it is set.
func redactionRowsOfUnit(
	ctx context.Context, q *db.Queries, unit history.Unit, after *history.RedactionCursor, limit int,
) ([]jobstore.RedactionRow, error) {
	if after == nil {
		rows, err := q.ListRedactionsOfUnit(ctx, db.ListRedactionsOfUnitParams{
			Namespace: unit.Namespace.String(), Tool: unit.Tool, UnitID: unit.ID, MaxRows: int64(limit),
		})
		if err != nil {
			return nil, fmt.Errorf("select redactions of unit: %w", err)
		}

		out := make([]jobstore.RedactionRow, 0, len(rows))
		for i := range rows {
			out = append(out, jobstore.RedactionRow(rows[i]))
		}

		return out, nil
	}

	rows, err := q.ListRedactionsOfUnitAfter(ctx, db.ListRedactionsOfUnitAfterParams{
		Namespace: unit.Namespace.String(), Tool: unit.Tool, UnitID: unit.ID,
		AfterMs: codec.Millis(after.At), AfterID: string(after.ID), MaxRows: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("select redactions of unit after a cursor: %w", err)
	}

	out := make([]jobstore.RedactionRow, 0, len(rows))
	for i := range rows {
		out = append(out, jobstore.RedactionRow(rows[i]))
	}

	return out, nil
}

// redactionWithTargets returns the record of row with its shred targets, read
// with q, in the order of the targets.
func redactionWithTargets(ctx context.Context, q *db.Queries, row jobstore.RedactionRow) (history.Redaction, error) {
	rows, err := q.ListRedactionTargets(ctx, row.ID)
	if err != nil {
		return history.Redaction{}, fmt.Errorf("select shred targets: %w", err)
	}

	targets := make([]history.ShredTarget, 0, len(rows))

	for i := range rows {
		target, convErr := jobstore.FromRedactionTargetRow(jobstore.RedactionTargetRow(rows[i]))
		if convErr != nil {
			return history.Redaction{}, convErr
		}

		targets = append(targets, target)
	}

	return jobstore.FromRedactionRow(row, targets)
}
