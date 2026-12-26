package changeorder_test

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/changeorder/changeordertest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// memNamespace is a namespace of the reference adapter.
type memNamespace struct {
	id      string
	version int64
}

// memUnit is an inventory row of the reference adapter.
type memUnit struct {
	ns      namespace.Name
	tool    string
	name    string
	deleted bool
}

// memRow is a stored change order: its record and the stable ID of its
// namespace.
type memRow struct {
	rec  changeorder.Record
	nsID string
}

// memStore is the reference adapter in memory. It keeps the rules of the
// port in the plainest form, so each case of the suite runs before any SQL
// adapter.
type memStore struct {
	mu      sync.Mutex
	seq     int
	ns      map[namespace.Name]*memNamespace
	units   map[string]memUnit
	orders  map[changeorder.ID]memRow
	entries []audit.Entry
}

var _ changeorder.Store = (*memStore)(nil)

func newMemStore() *memStore {
	return &memStore{
		mu: sync.Mutex{}, seq: 0,
		ns: map[namespace.Name]*memNamespace{}, units: map[string]memUnit{},
		orders: map[changeorder.ID]memRow{}, entries: nil,
	}
}

func (s *memStore) CreateChangeOrder(
	_ context.Context,
	o changeorder.Order,
	w changeorder.Fenced,
) (changeorder.Order, error) {
	f, e := w.Fence, w.Entries
	if err := changeorder.CheckWrite(o.Namespace(), w); err != nil {
		return changeorder.Order{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	n, err := s.fence(f)
	if err != nil {
		return changeorder.Order{}, err
	}

	if !initial(o) {
		return changeorder.Order{}, changeorder.ErrInvalid
	}

	units := o.Current().Units()
	for i := range units {
		u := &units[i]
		row, ok := s.units[u.UnitID()]
		if !ok || row.deleted || row.ns != f.Namespace || row.tool != u.Tool() || row.name != u.UnitName() {
			return changeorder.Order{}, fmt.Errorf(
				"%w: units[%d] is not a unit of the namespace",
				changeorder.ErrInvalid,
				i,
			)
		}
	}

	if err := s.checkLimits(n.id, o); err != nil {
		return changeorder.Order{}, err
	}

	s.orders[o.ID()] = memRow{rec: record(o), nsID: n.id}
	s.entries = append(s.entries, e...)

	return o, nil
}

func initial(o changeorder.Order) bool {
	return o.State() == changeorder.StatePlanning && o.Current().Number() == 1 && o.Version() == 1
}

// record returns the stored fields of o.
func record(o changeorder.Order) changeorder.Record {
	return o.Record()
}

func (s *memStore) GetChangeOrder(_ context.Context, id changeorder.ID) (changeorder.Order, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	o, _, err := s.read(id)

	return o, err
}

func (s *memStore) ListChangeOrders(_ context.Context, q changeorder.Filter) (changeorder.Page, error) {
	size, err := q.Check()
	if err != nil {
		return changeorder.Page{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	n, ok := s.ns[q.Namespace]
	if !ok {
		return changeorder.Page{}, fmt.Errorf("%w: namespace %q", changeorder.ErrInvalid, q.Namespace)
	}

	var after *changeorder.Cursor

	if q.PageToken != "" {
		c, err := changeorder.ParsePageToken(q.PageToken, n.id)
		if err != nil {
			return changeorder.Page{}, err
		}

		after = &c
	}

	rows := s.matching(n.id, q, after)

	page := changeorder.Page{Orders: nil, NextPageToken: ""}

	for i := range rows {
		if i == size {
			last := page.Orders[len(page.Orders)-1]
			page.NextPageToken = changeorder.Cursor{
				NamespaceID: n.id, CreatedAtMs: last.CreatedAt().UnixMilli(), ID: last.ID(),
			}.PageToken()

			break
		}

		o, err := changeorder.Restore(rows[i].rec)
		if err != nil {
			return changeorder.Page{}, err
		}

		page.Orders = append(page.Orders, o)
	}

	return page, nil
}

func (s *memStore) CloseChangeOrder(
	_ context.Context, id changeorder.ID, c changeorder.Closure, version int64, w changeorder.Fenced,
) (changeorder.Order, error) {
	return s.end(id, w, func(o changeorder.Order) (changeorder.Order, error) {
		if o.Version() != version {
			return changeorder.Order{}, fmt.Errorf(
				"%w: version %d, stored %d",
				changeorder.ErrConflict,
				version,
				o.Version(),
			)
		}

		return o.Close(c)
	})
}

func (s *memStore) ExpireChangeOrder(
	_ context.Context, id changeorder.ID, now time.Time, w changeorder.Fenced,
) (changeorder.Order, error) {
	return s.end(id, w, func(o changeorder.Order) (changeorder.Order, error) { return o.Expire(now) })
}

// MakeNamespace makes the namespace name with a new ID.
func (s *memStore) MakeNamespace(t *testing.T, name namespace.Name) namespace.Fence {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()

	s.seq++
	s.ns[name] = &memNamespace{id: fmt.Sprintf("ns-%d", s.seq), version: 1}

	return namespace.Fence{Namespace: name, FailoverVersion: 1}
}

// BumpFence raises the failover version of the namespace name.
func (s *memStore) BumpFence(t *testing.T, name namespace.Name) namespace.Fence {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()

	n, ok := s.ns[name]
	if !ok {
		t.Fatalf("no namespace %q", name)
	}

	n.version++

	return namespace.Fence{Namespace: name, FailoverVersion: n.version}
}

// AddUnit adds a unit to the inventory of ns.
func (s *memStore) AddUnit(t *testing.T, ns namespace.Name, tool, name string) identity.Object {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()

	s.seq++
	id := fmt.Sprintf("unit-%d", s.seq)
	s.units[id] = memUnit{ns: ns, tool: tool, name: name, deleted: false}

	u, err := identity.UnitObject(tool, ns, name)
	if err != nil {
		t.Fatalf("UnitObject: %v", err)
	}

	return u.WithUnitID(id)
}

// DeleteUnit marks the unit u deleted.
func (s *memStore) DeleteUnit(t *testing.T, u identity.Object) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()

	row := s.units[u.UnitID()]
	row.deleted = true
	s.units[u.UnitID()] = row
}

// RemakeNamespace makes the namespace name again with a new ID and no unit.
func (s *memStore) RemakeNamespace(t *testing.T, name namespace.Name) namespace.Fence {
	t.Helper()
	s.mu.Lock()

	for id, u := range s.units {
		if u.ns == name {
			delete(s.units, id)
		}
	}

	s.mu.Unlock()

	return s.MakeNamespace(t, name)
}

// DamageTitle writes a title with a newline into the stored row of id.
func (s *memStore) DamageTitle(t *testing.T, id changeorder.ID) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()

	r := s.orders[id]
	r.rec.Title = "damaged\ntitle"
	s.orders[id] = r
}

// AuditEntries returns the audit entries of ns.
func (s *memStore) AuditEntries(t *testing.T, ns namespace.Name) []audit.Entry {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()

	var out []audit.Entry

	for i := range s.entries {
		if s.entries[i].Namespace == ns {
			out = append(out, s.entries[i])
		}
	}

	return out
}

// fence checks f against the stored namespace. The caller holds mu.
func (s *memStore) fence(f namespace.Fence) (*memNamespace, error) {
	n, ok := s.ns[f.Namespace]
	if !ok {
		return nil, namespace.ErrNotFound
	}

	if n.version != f.FailoverVersion {
		return nil, namespace.ErrFenced
	}

	return n, nil
}

// checkLimits counts the open change orders. The caller holds mu.
func (s *memStore) checkLimits(nsID string, o changeorder.Order) error {
	open := 0
	perUnit := map[string]int{}

	for id := range s.orders {
		r := s.orders[id]
		if r.nsID != nsID || r.rec.State.Terminal() {
			continue
		}

		open++

		for i := range r.rec.Units {
			perUnit[r.rec.Units[i].UnitID()]++
		}
	}

	if open >= changeorder.MaxOpenPerNamespace {
		return fmt.Errorf("%w: %d open change orders in the namespace", changeorder.ErrLimit, open)
	}

	units := o.Current().Units()
	for i := range units {
		if n := perUnit[units[i].UnitID()]; n >= changeorder.MaxOpenPerUnit {
			return fmt.Errorf("%w: unit %s is in %d open change orders", changeorder.ErrLimit, units[i], n)
		}
	}

	return nil
}

// read returns the stored order of id, rebuilt through Restore. A row of a
// namespace that no longer has that ID is not found. The caller holds mu.
func (s *memStore) read(id changeorder.ID) (changeorder.Order, string, error) {
	r, ok := s.orders[id]
	if !ok {
		return changeorder.Order{}, "", changeorder.ErrNotFound
	}

	n, ok := s.ns[r.rec.Namespace]
	if !ok || n.id != r.nsID {
		return changeorder.Order{}, "", changeorder.ErrNotFound
	}

	o, err := changeorder.Restore(r.rec)
	if err != nil {
		return changeorder.Order{}, "", err
	}

	return o, r.nsID, nil
}

// matching returns the rows of the filter after the cursor, in list order.
// The caller holds mu.
func (s *memStore) matching(nsID string, q changeorder.Filter, after *changeorder.Cursor) []memRow {
	var rows []memRow

	for id := range s.orders {
		r := s.orders[id]
		if r.nsID == nsID && keeps(q, &r.rec) && isAfter(&r.rec, after) {
			rows = append(rows, r)
		}
	}

	slices.SortFunc(rows, func(a, b memRow) int {
		return cmp.Or(a.rec.CreatedAt.Compare(b.rec.CreatedAt), cmp.Compare(a.rec.ID, b.rec.ID))
	})

	return rows
}

// keeps reports whether the filter q keeps the record r.
func keeps(q changeorder.Filter, r *changeorder.Record) bool {
	if len(q.States) > 0 && !slices.Contains(q.States, r.State) {
		return false
	}

	if q.Author != "" && r.Creator.PrincipalID != q.Author {
		return false
	}

	return q.Unit == "" || slices.ContainsFunc(r.Units, func(u identity.Object) bool { return u.UnitID() == q.Unit })
}

// isAfter reports whether r comes after the cursor.
func isAfter(r *changeorder.Record, after *changeorder.Cursor) bool {
	if after == nil {
		return true
	}

	ms := r.CreatedAt.UnixMilli()

	return ms > after.CreatedAtMs || (ms == after.CreatedAtMs && r.ID > after.ID)
}

// end writes the result of a domain change of the stored order id. The
// fence of another namespace answers as an unknown ID.
func (s *memStore) end(
	id changeorder.ID, w changeorder.Fenced, change func(changeorder.Order) (changeorder.Order, error),
) (changeorder.Order, error) {
	f, e := w.Fence, w.Entries
	if err := changeorder.CheckWrite(f.Namespace, w); err != nil {
		return changeorder.Order{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	n, err := s.fence(f)
	if err != nil {
		return changeorder.Order{}, err
	}

	o, nsID, err := s.read(id)
	if err != nil {
		return changeorder.Order{}, err
	}

	if nsID != n.id || o.Namespace() != f.Namespace {
		return changeorder.Order{}, changeorder.ErrNotFound
	}

	next, err := change(o)
	if err != nil {
		return changeorder.Order{}, err
	}

	s.orders[id] = memRow{rec: record(next), nsID: nsID}
	s.entries = append(s.entries, e...)

	return next, nil
}

// TestRunStoreReference runs the suite against the reference adapter.
func TestRunStoreReference(t *testing.T) {
	t.Parallel()

	changeordertest.RunStore(t, func(t *testing.T) changeorder.Store {
		t.Helper()

		return newMemStore()
	})
}
