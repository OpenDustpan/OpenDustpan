package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/historyshredsvc"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

var _ history.RedactionLog = (*Store)(nil)

var _ historyshredsvc.Log = (*Store)(nil)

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

	r.Targets = jobstore.PendingTargets(targets, r.At)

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
// with history.ErrRedacted. A record that a restore stopped does not count: r
// takes its place.
func insertRedactionTx(
	ctx context.Context, q *db.Queries, row jobstore.RedactionRow, r history.Redaction,
) (history.Redaction, error) {
	err := q.DeleteStoppedRedaction(ctx, db.DeleteStoppedRedactionParams{
		Namespace: row.Namespace, Tool: row.Tool, UnitID: row.UnitID, Kind: row.Kind, ItemID: row.ItemID,
	})
	if err != nil {
		return history.Redaction{}, fmt.Errorf("delete the stopped redaction: %w", err)
	}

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
			NextTryAtMs: codec.Millis(r.Targets[i].NextTryAt),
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
	return appendAuditEntry(ctx, t.locked, e)
}

// GetRedaction implements history.RedactionLog.
func (s *Store) GetRedaction(
	ctx context.Context, ns namespace.Name, id history.RedactionID,
) (history.Redaction, error) {
	var out history.Redaction

	err := s.inSnapshotTx(ctx, func(q *db.Queries) error {
		row, err := q.GetRedaction(ctx, db.GetRedactionParams{ID: string(id), Namespace: ns.String()})
		if errors.Is(err, pgx.ErrNoRows) {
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
	var out history.Redaction

	err := s.inSnapshotTx(ctx, func(q *db.Queries) error {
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

	var out []history.Redaction

	err := s.inSnapshotTx(ctx, func(q *db.Queries) error {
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

// DueShreds implements historyshredsvc.Log.
func (s *Store) DueShreds(
	ctx context.Context, target string, now time.Time, limit int,
) ([]historyshredsvc.Due, error) {
	if err := jobstore.CheckRedactionPage(limit); err != nil {
		return nil, fmt.Errorf("list due shreds: %w", err)
	}

	var out []historyshredsvc.Due

	err := s.inSnapshotTx(ctx, func(q *db.Queries) error {
		rows, err := q.ListDueRedactions(ctx, db.ListDueRedactionsParams{
			Ref: target, NowMs: codec.Millis(now), MaxRows: int64(limit),
		})
		if err != nil {
			return fmt.Errorf("select due redactions: %w", err)
		}

		out = make([]historyshredsvc.Due, 0, len(rows))
		for i := range rows {
			out = append(out, historyshredsvc.Due{
				ID: history.RedactionID(rows[i].ID), Namespace: namespace.Name(rows[i].Namespace),
			})
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// StartShred implements historyshredsvc.Log.
func (s *Store) StartShred(
	ctx context.Context, start historyshredsvc.Start, e audit.Entry, fence namespace.Fence,
) (historyshredsvc.Try, error) {
	if err := start.Validate(); err != nil {
		return historyshredsvc.Try{}, err
	}

	e, err := jobstore.CheckShredEntry(e, start.At, fence)
	if err != nil {
		return historyshredsvc.Try{}, err
	}

	var out historyshredsvc.Try

	err = s.inFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		var startErr error

		out, startErr = jobstore.StartShred(ctx, shredTx{locked: locked}, start, e, fence.Namespace)

		return startErr
	})
	if err != nil {
		return historyshredsvc.Try{}, err
	}

	return out, nil
}

// FinishShred implements historyshredsvc.Log.
func (s *Store) FinishShred(
	ctx context.Context, f historyshredsvc.Finish, e audit.Entry, fence namespace.Fence,
) error {
	if err := f.Validate(); err != nil {
		return err
	}

	e, err := jobstore.CheckShredEntry(e, f.At, fence)
	if err != nil {
		return err
	}

	return s.inFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		return jobstore.FinishShred(ctx, shredTx{locked: locked}, f, e, fence.Namespace)
	})
}

// NoteShredFailure implements historyshredsvc.Log.
func (s *Store) NoteShredFailure(
	ctx context.Context, f historyshredsvc.Failure, e audit.Entry, fence namespace.Fence,
) error {
	if err := jobstore.CheckShredFailure(f); err != nil {
		return err
	}

	e, err := jobstore.CheckShredEntry(e, f.At, fence)
	if err != nil {
		return err
	}

	return s.inFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		return jobstore.NoteShredFailure(ctx, shredTx{locked: locked}, f, e, fence.Namespace)
	})
}

// RequeueShreds implements historyshredsvc.Log. It opens its own
// transaction. A restore calls it while it holds maintenance mode, so the
// transaction does not check the state of the installation. It checks the fence
// and changes only the targets of the records of the namespace of the fence.
func (s *Store) RequeueShreds(ctx context.Context, names []string, fence namespace.Fence) error {
	if slices.Contains(names, "") {
		return fmt.Errorf("%w: a requeued shred target has no name", history.ErrInvalidRedaction)
	}

	return s.inControlFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		q := locked.Queries()

		for _, name := range names {
			params := db.RequeueRedactionTargetParams{Ref: name, Namespace: fence.Namespace.String()}
			if _, err := q.RequeueRedactionTarget(ctx, params); err != nil {
				return fmt.Errorf("requeue shred target: %w", err)
			}
		}

		return nil
	})
}

// shredTx implements jobstore.ShredTx on one write transaction. The transaction
// holds the namespace row for update, because each write of a try appends an
// audit entry. So two tries in one namespace run one after the other.
type shredTx struct {
	locked auditlock.Tx
}

var _ jobstore.ShredTx = shredTx{locked: auditlock.Tx{}}

// ShredTarget implements jobstore.ShredTx.
//
// Defense in depth: the fence checks the namespace of the transaction, and this
// lookup scopes the record to the namespace of the fence. Both stay so that a
// record of another namespace is never changed.
func (t shredTx) ShredTarget(
	ctx context.Context, ns namespace.Name, id history.RedactionID, target string,
) (jobstore.RedactionTargetRow, string, error) {
	keys, err := t.locked.Queries().
		GetRedactionKeyBlobs(ctx, db.GetRedactionKeyBlobsParams{ID: string(id), Namespace: ns.String()})
	if errors.Is(err, pgx.ErrNoRows) {
		return jobstore.RedactionTargetRow{}, "", history.ErrRedactionNotFound
	}

	if err != nil {
		return jobstore.RedactionTargetRow{}, "", fmt.Errorf("select key blobs of a redaction: %w", err)
	}

	row, err := t.locked.Queries().
		GetRedactionTarget(ctx, db.GetRedactionTargetParams{RedactionID: string(id), Ref: target})
	if errors.Is(err, pgx.ErrNoRows) {
		return jobstore.RedactionTargetRow{}, "", history.ErrTargetNotFound
	}

	if err != nil {
		return jobstore.RedactionTargetRow{}, "", fmt.Errorf("select shred target: %w", err)
	}

	return jobstore.RedactionTargetRow(row), keys, nil
}

// UpdateShredTarget implements jobstore.ShredTx.
func (t shredTx) UpdateShredTarget(
	ctx context.Context, id history.RedactionID, row jobstore.RedactionTargetRow,
) error {
	n, err := t.locked.Queries().UpdateRedactionTarget(ctx, db.UpdateRedactionTargetParams{
		State: row.State, DoneAtMs: row.DoneAtMs, Attempts: row.Attempts, LastTryAtMs: row.LastTryAtMs,
		NextTryAtMs: row.NextTryAtMs, Reason: row.Reason, Failures: row.Failures, ErasedCount: row.ErasedCount,
		TryID: row.TryID, RedactionID: string(id), Ref: row.Ref,
	})
	if err != nil {
		return fmt.Errorf("update shred target: %w", err)
	}

	if n != 1 {
		return jobstore.ErrShredNotStored
	}

	return nil
}

// UpdateKeyBlobs implements jobstore.ShredTx.
//
// Defense in depth: the transaction checks the fence and ShredTarget reads
// the record scoped to the namespace. This write checks the namespace too, so
// a future caller cannot rewrite the key blobs of another namespace.
func (t shredTx) UpdateKeyBlobs(
	ctx context.Context, ns namespace.Name, id history.RedactionID, keys string,
) error {
	n, err := t.locked.Queries().UpdateRedactionKeyBlobs(ctx, db.UpdateRedactionKeyBlobsParams{
		KeyBlobs: keys, ID: string(id), Namespace: ns.String(),
	})
	if err != nil {
		return fmt.Errorf("update key blobs of a redaction: %w", err)
	}

	if n != 1 {
		return jobstore.ErrShredNotStored
	}

	return nil
}

// AppendAuditEntry implements jobstore.ShredTx.
func (t shredTx) AppendAuditEntry(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	return appendAuditEntry(ctx, t.locked, e)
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
	if errors.Is(err, pgx.ErrNoRows) {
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
