// Package changeorderstore holds the rules of the change order tables that
// the SQLite and PostgreSQL adapters share: the checks of a create in its
// transaction, the rebuild of a stored row through the domain checks, the
// end of a change order and the pages of a list. An adapter gives it a Tx,
// which reads and writes the rows of one transaction, so the adapters
// differ in their queries only.
//
// A stored row is untrusted when it is read, because a backup, a restore or
// another version of the server can have written it.
package changeorderstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ErrNoRow is the answer of a Tx read that finds no row.
var ErrNoRow = errors.New("no row")

// Row is one stored change order with the name of its namespace.
type Row struct {
	ID              string
	NamespaceName   string
	Title           string
	Description     string
	CreatorID       string
	CreatorSubject  string
	CreatorKind     string
	State           string
	Version         int64
	Revision        int64
	ClosedByID      string
	ClosedBySubject string
	ClosedByKind    string
	CloseReason     string
	// ClosedAtMs is nil when the change order is not closed.
	ClosedAtMs  *int64
	CreatedAtMs int64
	UpdatedAtMs int64
}

// UnitRow is one unit of a revision.
type UnitRow struct {
	UnitID string
	Tool   string
	Name   string
}

// InventoryRow is one inventory row of a unit ID in a namespace.
type InventoryRow struct {
	Tool    string
	Name    string
	Deleted bool
}

// ListQuery is one page query of a list.
type ListQuery struct {
	NamespaceID string
	// States is empty for each state, or holds the states as
	// "|planning|closed|".
	States  string
	Author  string
	UnitID  string
	AfterMs int64
	AfterID string
	Limit   int
}

// Tx reads and writes the change order rows of one transaction.
type Tx interface {
	Reader
	Writer
}

// Reader reads the rows of one transaction.
type Reader interface {
	// NamespaceID returns the stable ID of the namespace that has the name
	// now. In a create, PostgreSQL first takes a lock of the creates of the
	// namespace for the rest of the transaction.
	// ErrNoRow when no namespace has the name.
	NamespaceID(ctx context.Context, name namespace.Name) (string, error)
	// InventoryRows returns the inventory rows of the unit ID in the
	// namespace.
	InventoryRows(ctx context.Context, ns namespace.Name, unitID string) ([]InventoryRow, error)
	// CountOpen returns the count of the change orders of the namespace
	// that are not terminal.
	CountOpen(ctx context.Context, namespaceID string) (int64, error)
	// CountOpenOfUnit returns the count of the change orders that are not
	// terminal and whose current revision holds the unit.
	CountOpenOfUnit(ctx context.Context, unitID string) (int64, error)
	// Get returns one row. ErrNoRow when it does not exist.
	Get(ctx context.Context, id string) (Row, error)
	// Units returns the units of a revision, in their order.
	Units(ctx context.Context, id string, revision int64) ([]UnitRow, error)
	// List returns the rows of one page query.
	List(ctx context.Context, q ListQuery) ([]Row, error)
}

// Writer writes the rows of one transaction.
type Writer interface {
	// Insert stores the row r of the namespace with the stable ID
	// namespaceID and its units.
	Insert(ctx context.Context, namespaceID string, r Row, units []UnitRow) error
	// UpdateEnd writes the end fields of r when the stored version is
	// oldVersion, and returns the count of the rows that it changed.
	UpdateEnd(ctx context.Context, r Row, oldVersion int64) (int64, error)
	// Append appends one audit entry.
	Append(ctx context.Context, e audit.Entry) error
}

// unknownUnit is the one answer for a unit ID that is not a live unit of the
// namespace: unknown, of another namespace, deleted or of another name. So
// the answer never tells which case it is.
func unknownUnit(i int) error {
	return fmt.Errorf("%w: units[%d] is not a unit of the namespace", changeorder.ErrInvalid, i)
}

// Create checks o in the transaction of tx and stores it with its entries.
// The caller has checked the fence in the same transaction, and checks the
// fence and the entries with changeorder.CheckWrite before it.
func Create(ctx context.Context, tx Tx, o changeorder.Order, w changeorder.Fenced) error {
	f := w.Fence

	// Defense in depth: the caller runs changeorder.CheckWrite before the
	// transaction. This check stays so that a new caller cannot store a
	// change order of a namespace with the fence of another one.
	if f.Namespace == "" || o.Namespace() != f.Namespace {
		return fmt.Errorf("%w: the fence is not the fence of the namespace", changeorder.ErrInvalid)
	}

	// Defense in depth: the service makes each order with NewOrder, which sets
	// these values. This check does not rely on that, because Restore accepts
	// later states, revisions and versions.
	current := o.Current()
	if o.State() != changeorder.StatePlanning || current.Number() != 1 || o.Version() != 1 {
		return fmt.Errorf("%w: create requires planning, revision 1 and version 1", changeorder.ErrInvalid)
	}

	nsID, err := tx.NamespaceID(ctx, f.Namespace)
	if errors.Is(err, ErrNoRow) {
		return namespace.ErrNotFound
	}

	if err != nil {
		return fmt.Errorf("read namespace: %w", err)
	}

	units := current.Units()

	rows := make([]UnitRow, len(units))
	for i := range units {
		if err := checkUnit(ctx, tx, f.Namespace, i, &units[i]); err != nil {
			return err
		}

		rows[i] = UnitRow{UnitID: units[i].UnitID(), Tool: units[i].Tool(), Name: units[i].UnitName()}
	}

	if err := checkLimits(ctx, tx, nsID, rows); err != nil {
		return err
	}

	if err := tx.Insert(ctx, nsID, toRow(o), rows); err != nil {
		return fmt.Errorf("insert change order: %w", err)
	}

	return appendAll(ctx, tx, w.Entries)
}

// checkUnit checks that the unit u is a live unit of the namespace ns in
// the inventory, with the same tool and name.
func checkUnit(ctx context.Context, tx Tx, ns namespace.Name, i int, u *identity.Object) error {
	found, err := tx.InventoryRows(ctx, ns, u.UnitID())
	if err != nil {
		return fmt.Errorf("read unit: %w", err)
	}

	if len(found) != 1 || found[0].Deleted || found[0].Tool != u.Tool() || found[0].Name != u.UnitName() {
		return unknownUnit(i)
	}

	return nil
}

// checkLimits counts the open change orders of the namespace and of each
// unit in the transaction.
func checkLimits(ctx context.Context, tx Tx, nsID string, units []UnitRow) error {
	open, err := tx.CountOpen(ctx, nsID)
	if err != nil {
		return fmt.Errorf("count open change orders: %w", err)
	}

	if open >= changeorder.MaxOpenPerNamespace {
		return fmt.Errorf("%w: the namespace has %d open change orders, the limit is %d",
			changeorder.ErrLimit, open, changeorder.MaxOpenPerNamespace)
	}

	for i, u := range units {
		n, err := tx.CountOpenOfUnit(ctx, u.UnitID)
		if err != nil {
			return fmt.Errorf("count open change orders of a unit: %w", err)
		}

		if n >= changeorder.MaxOpenPerUnit {
			return fmt.Errorf("%w: units[%d] is in %d open change orders, the limit is %d",
				changeorder.ErrLimit, i, n, changeorder.MaxOpenPerUnit)
		}
	}

	return nil
}

func appendAll(ctx context.Context, tx Tx, e []audit.Entry) error {
	for i := range e {
		if err := tx.Append(ctx, e[i]); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}
	}

	return nil
}

// toRow returns the stored fields of o.
func toRow(o changeorder.Order) Row {
	r := Row{
		ID: o.ID().String(), NamespaceName: o.Namespace().String(), Title: o.Title(), Description: o.Description(),
		CreatorID: o.Creator().PrincipalID, CreatorSubject: o.Creator().Subject, CreatorKind: string(o.Creator().Kind),
		State: string(o.State()), Version: o.Version(), Revision: int64(o.Current().Number()),
		ClosedByID: "", ClosedBySubject: "", ClosedByKind: "", CloseReason: "", ClosedAtMs: nil,
		CreatedAtMs: o.CreatedAt().UnixMilli(), UpdatedAtMs: o.UpdatedAt().UnixMilli(),
	}

	if c, ok := o.Closure(); ok {
		at := c.At.UnixMilli()
		r.ClosedByID, r.ClosedBySubject, r.ClosedByKind = c.By.PrincipalID, c.By.Subject, string(c.By.Kind)
		r.CloseReason, r.ClosedAtMs = c.Reason, &at
	}

	return r
}

// Restore rebuilds a stored row and its units through changeorder.Restore.
// A row that fails a check gives changeorder.ErrInvalid and no value.
func Restore(r Row, units []UnitRow) (changeorder.Order, error) {
	ns := namespace.Name(r.NamespaceName)

	objs := make([]identity.Object, 0, len(units))
	for i, u := range units {
		o, err := identity.UnitObject(u.Tool, ns, u.Name)
		if err != nil {
			return changeorder.Order{}, fmt.Errorf("%w: stored units[%d]: %w", changeorder.ErrInvalid, i, err)
		}

		objs = append(objs, o.WithUnitID(u.UnitID))
	}

	rec := changeorder.Record{
		Namespace: ns, Title: r.Title, Description: r.Description, Units: objs,
		Creator: changeorder.Actor{
			PrincipalID: r.CreatorID, Subject: r.CreatorSubject, Kind: identity.Kind(r.CreatorKind), Agent: "",
		},
		ID: changeorder.ID(r.ID), State: changeorder.State(r.State), Version: r.Version, Revision: int(r.Revision),
		Closure:   nil,
		CreatedAt: time.UnixMilli(r.CreatedAtMs).UTC(), UpdatedAt: time.UnixMilli(r.UpdatedAtMs).UTC(),
	}

	if r.ClosedAtMs != nil {
		rec.Closure = &changeorder.Closure{
			By: changeorder.Actor{
				PrincipalID: r.ClosedByID, Subject: r.ClosedBySubject, Kind: identity.Kind(r.ClosedByKind), Agent: "",
			},
			Reason: r.CloseReason, At: time.UnixMilli(*r.ClosedAtMs).UTC(),
		}
	}

	o, err := changeorder.Restore(rec)
	if err != nil {
		return changeorder.Order{}, fmt.Errorf("stored change order %q: %w", r.ID, err)
	}

	return o, nil
}

// Get reads and rebuilds the change order id.
func Get(ctx context.Context, tx Tx, id changeorder.ID) (changeorder.Order, error) {
	if _, err := changeorder.ParseID(id.String()); err != nil {
		return changeorder.Order{}, changeorder.ErrNotFound
	}

	r, err := tx.Get(ctx, id.String())
	if errors.Is(err, ErrNoRow) {
		return changeorder.Order{}, changeorder.ErrNotFound
	}

	if err != nil {
		return changeorder.Order{}, fmt.Errorf("read change order: %w", err)
	}

	return withUnits(ctx, tx, r)
}

func withUnits(ctx context.Context, tx Tx, r Row) (changeorder.Order, error) {
	units, err := tx.Units(ctx, r.ID, r.Revision)
	if err != nil {
		return changeorder.Order{}, fmt.Errorf("read change order units: %w", err)
	}

	return Restore(r, units)
}

// End reads the change order id in the transaction of tx, applies change,
// and writes the result when the version that this transaction read is
// still stored. A change order of another namespace than the fence answers
// as an unknown ID. The caller has checked the fence in the same
// transaction.
func End(
	ctx context.Context, tx Tx, id changeorder.ID, w changeorder.Fenced,
	change func(changeorder.Order) (changeorder.Order, error),
) (changeorder.Order, error) {
	o, err := Get(ctx, tx, id)
	if err != nil {
		return changeorder.Order{}, err
	}

	// A change order of another namespace answers as an unknown ID, so the
	// fence of one namespace never tells that a change order of another
	// one exists.
	if o.Namespace() != w.Fence.Namespace {
		return changeorder.Order{}, changeorder.ErrNotFound
	}

	next, err := change(o)
	if err != nil {
		return changeorder.Order{}, err
	}

	n, err := tx.UpdateEnd(ctx, toRow(next), o.Version())
	if err != nil {
		return changeorder.Order{}, fmt.Errorf("update change order: %w", err)
	}

	if n != 1 {
		return changeorder.Order{}, fmt.Errorf(
			"%w: the change order changed in this transaction",
			changeorder.ErrConflict,
		)
	}

	if err := appendAll(ctx, tx, w.Entries); err != nil {
		return changeorder.Order{}, err
	}

	return next, nil
}

// CloseChange returns the change of a close with c at version.
func CloseChange(c changeorder.Closure, version int64) func(changeorder.Order) (changeorder.Order, error) {
	return func(o changeorder.Order) (changeorder.Order, error) {
		if o.Version() != version {
			return changeorder.Order{}, fmt.Errorf("%w: version %d, stored %d", changeorder.ErrConflict, version,
				o.Version())
		}

		return o.Close(c)
	}
}

// ExpireChange returns the change of an expiry at now.
func ExpireChange(now time.Time) func(changeorder.Order) (changeorder.Order, error) {
	return func(o changeorder.Order) (changeorder.Order, error) { return o.Expire(now) }
}

// List reads one page of the filter q in the transaction of tx.
func List(ctx context.Context, tx Tx, q changeorder.Filter) (changeorder.Page, error) {
	size, err := q.Check()
	if err != nil {
		return changeorder.Page{}, err
	}

	nsID, err := tx.NamespaceID(ctx, q.Namespace)
	if errors.Is(err, ErrNoRow) {
		return changeorder.Page{}, fmt.Errorf("%w: namespace %q", changeorder.ErrInvalid, q.Namespace)
	}

	if err != nil {
		return changeorder.Page{}, fmt.Errorf("read namespace: %w", err)
	}

	lq := ListQuery{
		NamespaceID: nsID, States: states(q.States), Author: q.Author, UnitID: q.Unit, AfterMs: -1,
		AfterID: "", Limit: size + 1,
	}

	c, after, err := q.Cursor(nsID)
	if err != nil {
		return changeorder.Page{}, err
	}

	if after {
		lq.AfterMs, lq.AfterID = c.CreatedAtMs, c.ID.String()
	}

	rows, err := tx.List(ctx, lq)
	if err != nil {
		return changeorder.Page{}, fmt.Errorf("list change orders: %w", err)
	}

	page := changeorder.Page{Orders: nil, NextPageToken: ""}

	for i := range rows {
		if i == size {
			last := page.Orders[len(page.Orders)-1]
			page.NextPageToken = changeorder.Cursor{
				NamespaceID: nsID, CreatedAtMs: last.CreatedAt().UnixMilli(), ID: last.ID(),
			}.PageToken()

			break
		}

		o, rowErr := withUnits(ctx, tx, rows[i])
		if rowErr != nil {
			return changeorder.Page{}, rowErr
		}

		page.Orders = append(page.Orders, o)
	}

	return page, nil
}

// states returns the states as "|a|b|", or "" for no state.
func states(ss []changeorder.State) string {
	if len(ss) == 0 {
		return ""
	}

	parts := make([]string, len(ss))
	for i, s := range ss {
		parts[i] = string(s)
	}

	return "|" + strings.Join(parts, "|") + "|"
}

// UnitKey is the key of the units of one revision of a change order.
type UnitKey struct {
	ID       string
	Revision int64
}

// StagedRow is one staged change order row of a backup.
type StagedRow struct {
	Row

	// HasNamespace is false when the backup holds no namespace of the
	// stable ID of the row.
	HasNamespace bool
}

// CheckStaged checks each staged change order row of a backup with its
// units, through the checks of Restore. It returns the first error, which
// the caller wraps with backup.ErrCorrupt.
func CheckStaged(rows []StagedRow, units map[UnitKey][]UnitRow) error {
	for i := range rows {
		r := &rows[i]
		// A change order of a namespace that the backup does not hold is
		// corrupt.
		if !r.HasNamespace {
			return fmt.Errorf("%w: staged change order %q has no namespace", changeorder.ErrInvalid, r.ID)
		}

		if _, err := Restore(r.Row, units[UnitKey{ID: r.ID, Revision: r.Revision}]); err != nil {
			return err
		}
	}

	return nil
}
