package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/internal/store/changeorderstore"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var _ changeorder.Store = (*Store)(nil)

// changeOrderTx is the changeorderstore.Tx of one PostgreSQL transaction.
type changeOrderTx struct {
	q *db.Queries
	// locked is the audit lock of a write, and the zero value in a read, which
	// appends nothing.
	locked auditlock.Tx
	// lock makes NamespaceID take the lock of the change order creates of
	// the namespace for the rest of the transaction, so two creates count
	// the open change orders one after the other.
	lock bool
}

var _ changeorderstore.Tx = changeOrderTx{q: nil, locked: auditlock.Tx{}, lock: false}

func (t changeOrderTx) NamespaceID(ctx context.Context, name namespace.Name) (string, error) {
	if t.lock {
		if err := t.q.LockChangeOrderCreates(ctx, name.String()); err != nil {
			return "", fmt.Errorf("lock the change order creates of namespace %q: %w", name, err)
		}
	}

	id, err := t.q.GetNamespaceID(ctx, name.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return "", changeorderstore.ErrNoRow
	}

	return id, err
}

func (t changeOrderTx) InventoryRows(
	ctx context.Context,
	ns namespace.Name,
	unitID string,
) ([]changeorderstore.InventoryRow, error) {
	rows, err := t.q.GetChangeOrderUnitOfNamespace(ctx, db.GetChangeOrderUnitOfNamespaceParams{
		Namespace: ns.String(), UnitID: unitID,
	})
	if err != nil {
		return nil, err
	}

	out := make([]changeorderstore.InventoryRow, len(rows))
	for i, r := range rows {
		out[i] = changeorderstore.InventoryRow{Tool: r.Tool, Name: r.Name, Deleted: r.Deleted}
	}

	return out, nil
}

func (t changeOrderTx) CountOpen(ctx context.Context, namespaceID string) (int64, error) {
	return t.q.CountOpenChangeOrders(ctx, namespaceID)
}

func (t changeOrderTx) CountOpenOfUnit(ctx context.Context, unitID string) (int64, error) {
	return t.q.CountOpenChangeOrdersOfUnit(ctx, unitID)
}

func (t changeOrderTx) Insert(
	ctx context.Context,
	namespaceID string,
	r changeorderstore.Row,
	units []changeorderstore.UnitRow,
) error {
	err := t.q.InsertChangeOrder(ctx, db.InsertChangeOrderParams{
		ID: r.ID, NamespaceID: namespaceID, Title: r.Title, Description: r.Description, CreatorID: r.CreatorID,
		CreatorSubject: r.CreatorSubject, CreatorKind: r.CreatorKind, State: r.State, Version: r.Version,
		Revision: r.Revision, CreatedAtMs: r.CreatedAtMs, UpdatedAtMs: r.UpdatedAtMs,
	})
	if err != nil {
		return changeOrderWriteError(err)
	}

	for i, u := range units {
		unitErr := t.q.InsertChangeOrderUnit(ctx, db.InsertChangeOrderUnitParams{
			ChangeOrderID: r.ID, Revision: r.Revision, UnitID: u.UnitID, Tool: u.Tool, Name: u.Name, Position: int64(i),
		})
		if unitErr != nil {
			return changeOrderWriteError(unitErr)
		}
	}

	return nil
}

func (t changeOrderTx) Get(ctx context.Context, id string) (changeorderstore.Row, error) {
	r, err := t.q.GetChangeOrder(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return changeorderstore.Row{}, changeorderstore.ErrNoRow
	}

	if err != nil {
		return changeorderstore.Row{}, err
	}

	return changeOrderRow(db.ListChangeOrdersRow(r)), nil
}

// changeOrderRow returns the shared row of a stored row.
func changeOrderRow(r db.ListChangeOrdersRow) changeorderstore.Row {
	var closedAt *int64
	if r.ClosedAtMs.Valid {
		v := r.ClosedAtMs.Int64
		closedAt = &v
	}

	return changeorderstore.Row{
		ID: r.ID, NamespaceName: r.NamespaceName, Title: r.Title, Description: r.Description, CreatorID: r.CreatorID,
		CreatorSubject: r.CreatorSubject, CreatorKind: r.CreatorKind, State: r.State, Version: r.Version,
		Revision: r.Revision, ClosedByID: r.ClosedByID, ClosedBySubject: r.ClosedBySubject,
		ClosedByKind: r.ClosedByKind, CloseReason: r.CloseReason, ClosedAtMs: closedAt,
		CreatedAtMs: r.CreatedAtMs, UpdatedAtMs: r.UpdatedAtMs,
	}
}

func (t changeOrderTx) Units(ctx context.Context, id string, revision int64) ([]changeorderstore.UnitRow, error) {
	rows, err := t.q.ListChangeOrderUnits(ctx, db.ListChangeOrderUnitsParams{ChangeOrderID: id, Revision: revision})
	if err != nil {
		return nil, err
	}

	out := make([]changeorderstore.UnitRow, len(rows))
	for i, r := range rows {
		out[i] = changeorderstore.UnitRow{UnitID: r.UnitID, Tool: r.Tool, Name: r.Name}
	}

	return out, nil
}

func (t changeOrderTx) List(ctx context.Context, q changeorderstore.ListQuery) ([]changeorderstore.Row, error) {
	rows, err := t.q.ListChangeOrders(ctx, db.ListChangeOrdersParams{
		NamespaceID: q.NamespaceID, States: q.States, Author: q.Author, UnitID: q.UnitID,
		AfterMs: q.AfterMs, AfterID: q.AfterID, PageLimit: int64(q.Limit),
	})
	if err != nil {
		return nil, err
	}

	out := make([]changeorderstore.Row, len(rows))
	for i := range rows {
		out[i] = changeOrderRow(rows[i])
	}

	return out, nil
}

func (t changeOrderTx) UpdateEnd(ctx context.Context, r changeorderstore.Row, oldVersion int64) (int64, error) {
	closedAt := pgtype.Int8{Int64: 0, Valid: false}
	if r.ClosedAtMs != nil {
		closedAt = pgtype.Int8{Int64: *r.ClosedAtMs, Valid: true}
	}

	n, err := t.q.UpdateChangeOrderEnd(ctx, db.UpdateChangeOrderEndParams{
		State: r.State, NewVersion: r.Version, ClosedByID: r.ClosedByID, ClosedBySubject: r.ClosedBySubject,
		ClosedByKind: r.ClosedByKind, CloseReason: r.CloseReason, ClosedAtMs: closedAt, UpdatedAtMs: r.UpdatedAtMs,
		ID: r.ID, OldVersion: oldVersion,
	})

	return n, changeOrderWriteError(err)
}

// changeOrderWriteError returns the domain error of a driver error of a
// change order write: changeorder.ErrConflict for a unique violation and
// changeorder.ErrInvalid for a check violation. It does not wrap the driver
// error, so no caller sees it. Any other error stays as it is.
//
// Defense in depth: the domain checks of a change order and the check of
// the version run before each write. This translation stays so that a row
// that the schema refuses never gives a driver error to a caller.
func changeOrderWriteError(err error) error {
	switch {
	case err == nil:
		return nil
	case isUniqueViolation(err):
		return fmt.Errorf("%w: the store has a change order row with the same key", changeorder.ErrConflict)
	case isCheckViolation(err):
		return fmt.Errorf("%w: the store refused the change order row", changeorder.ErrInvalid)
	default:
		return err
	}
}

func (t changeOrderTx) Append(ctx context.Context, e audit.Entry) error {
	_, err := appendAuditEntry(ctx, t.locked, e)

	return err
}

// CreateChangeOrder implements changeorder.Store. The fence, the units, the limits,
// the insert and the audit entries run in one transaction.
func (s *Store) CreateChangeOrder(
	ctx context.Context,
	o changeorder.Order,
	w changeorder.Fenced,
) (changeorder.Order, error) {
	if err := changeorder.CheckWrite(o.Namespace(), w); err != nil {
		return changeorder.Order{}, err
	}

	err := s.inFencedUpdateTx(ctx, w.Fence, func(locked auditlock.Tx) error {
		q := locked.Queries()

		if err := changeorderstore.Create(ctx, changeOrderTx{q: q, locked: locked, lock: true}, o, w); err != nil {
			return err
		}

		// The answer of an Idempotency-Key is the last step of the
		// transaction of the write.
		return finishCompletion(ctx, q, o)
	})
	if err != nil {
		return changeorder.Order{}, err
	}

	return o, nil
}

// GetChangeOrder implements changeorder.Store.
func (s *Store) GetChangeOrder(ctx context.Context, id changeorder.ID) (changeorder.Order, error) {
	var o changeorder.Order

	err := s.inSnapshotTx(ctx, func(q *db.Queries) error {
		var err error

		o, err = changeorderstore.Get(ctx, changeOrderTx{q: q, locked: auditlock.Tx{}, lock: false}, id)

		return err
	})
	if err != nil {
		return changeorder.Order{}, err
	}

	return o, nil
}

// ListChangeOrders implements changeorder.Store.
func (s *Store) ListChangeOrders(ctx context.Context, q changeorder.Filter) (changeorder.Page, error) {
	var page changeorder.Page

	err := s.inSnapshotTx(ctx, func(dq *db.Queries) error {
		var err error

		page, err = changeorderstore.List(ctx, changeOrderTx{q: dq, locked: auditlock.Tx{}, lock: false}, q)

		return err
	})
	if err != nil {
		return changeorder.Page{}, err
	}

	return page, nil
}

// CloseChangeOrder implements changeorder.Store.
func (s *Store) CloseChangeOrder(
	ctx context.Context, id changeorder.ID, c changeorder.Closure, version int64, w changeorder.Fenced,
) (changeorder.Order, error) {
	return s.endChangeOrder(ctx, id, w, changeorderstore.CloseChange(c, version))
}

// ExpireChangeOrder implements changeorder.Store.
func (s *Store) ExpireChangeOrder(
	ctx context.Context, id changeorder.ID, now time.Time, w changeorder.Fenced,
) (changeorder.Order, error) {
	return s.endChangeOrder(ctx, id, w, changeorderstore.ExpireChange(now))
}

// endChangeOrder runs the end of a change order in one fenced transaction.
func (s *Store) endChangeOrder(
	ctx context.Context, id changeorder.ID, w changeorder.Fenced,
	change func(changeorder.Order) (changeorder.Order, error),
) (changeorder.Order, error) {
	if err := changeorder.CheckWrite(w.Fence.Namespace, w); err != nil {
		return changeorder.Order{}, err
	}

	var out changeorder.Order

	err := s.inFencedUpdateTx(ctx, w.Fence, func(locked auditlock.Tx) error {
		q := locked.Queries()

		var err error

		out, err = changeorderstore.End(ctx, changeOrderTx{q: q, locked: locked, lock: false}, id, w, change)
		if err != nil {
			return err
		}

		// The answer of an Idempotency-Key is the last step of the
		// transaction of the write. An expiry runs with no key.
		return finishCompletion(ctx, q, out)
	})
	if err != nil {
		return changeorder.Order{}, fmt.Errorf("end change order: %w", err)
	}

	return out, nil
}
