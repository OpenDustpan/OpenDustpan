package changeordersvc_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changeordersvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// errStore is the error of a store that fails on purpose.
var errStore = errors.New("store failed on purpose")

// t0 is the time of each create of the tests.
func t0() time.Time {
	return time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
}

// fakeStore is a change order store in memory. It keeps the rules of the
// port that the service relies on: the fence check, the audit entries in the
// write, the domain value that decides each end. It counts the writes.
type fakeStore struct {
	mu        sync.Mutex
	orders    map[changeorder.ID]changeorder.Order
	order     []changeorder.ID
	entries   []audit.Entry
	writes    int
	failList  map[namespace.Name]bool
	failWrite bool
	// listAll makes a list give the change orders of each namespace, as a
	// store with a broken filter does.
	listAll bool
	// foreignEnds counts the ends with the fence of a namespace that is not
	// the namespace of the change order.
	foreignEnds int
}

var _ changeorder.Store = (*fakeStore)(nil)

func newFakeStore() *fakeStore {
	return &fakeStore{
		mu: sync.Mutex{}, orders: map[changeorder.ID]changeorder.Order{}, order: nil, entries: nil, writes: 0,
		failList: map[namespace.Name]bool{}, failWrite: false, listAll: false, foreignEnds: 0,
	}
}

func (s *fakeStore) CreateChangeOrder(
	_ context.Context, o changeorder.Order, w changeorder.Fenced,
) (changeorder.Order, error) {
	if err := changeorder.CheckWrite(o.Namespace(), w); err != nil {
		return changeorder.Order{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.failWrite {
		return changeorder.Order{}, errStore
	}

	s.orders[o.ID()] = o
	s.order = append(s.order, o.ID())
	s.entries = append(s.entries, w.Entries...)
	s.writes++

	return o, nil
}

func (s *fakeStore) GetChangeOrder(_ context.Context, id changeorder.ID) (changeorder.Order, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	o, ok := s.orders[id]
	if !ok {
		return changeorder.Order{}, changeorder.ErrNotFound
	}

	return o, nil
}

func (s *fakeStore) ListChangeOrders(_ context.Context, q changeorder.Filter) (changeorder.Page, error) {
	if _, err := q.Check(); err != nil {
		return changeorder.Page{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.failList[q.Namespace] {
		return changeorder.Page{}, errStore
	}

	page := changeorder.Page{Orders: nil, NextPageToken: ""}

	for _, id := range s.order {
		o := s.orders[id]
		if o.Namespace() != q.Namespace && !s.listAll {
			continue
		}

		if len(q.States) > 0 && !slices.Contains(q.States, o.State()) {
			continue
		}

		if q.Unit != "" && !slices.ContainsFunc(o.Current().Units(), func(u identity.Object) bool {
			return u.UnitID() == q.Unit
		}) {
			continue
		}

		page.Orders = append(page.Orders, o)
	}

	return page, nil
}

func (s *fakeStore) CloseChangeOrder(
	_ context.Context, id changeorder.ID, c changeorder.Closure, version int64, w changeorder.Fenced,
) (changeorder.Order, error) {
	return s.end(id, w, func(o changeorder.Order) (changeorder.Order, error) {
		if o.Version() != version {
			return changeorder.Order{}, changeorder.ErrConflict
		}

		return o.Close(c)
	})
}

func (s *fakeStore) ExpireChangeOrder(
	_ context.Context, id changeorder.ID, now time.Time, w changeorder.Fenced,
) (changeorder.Order, error) {
	return s.end(id, w, func(o changeorder.Order) (changeorder.Order, error) { return o.Expire(now) })
}

func (s *fakeStore) end(
	id changeorder.ID, w changeorder.Fenced, change func(changeorder.Order) (changeorder.Order, error),
) (changeorder.Order, error) {
	s.countForeignEnd(id, w.Fence.Namespace)

	if err := changeorder.CheckWrite(w.Fence.Namespace, w); err != nil {
		return changeorder.Order{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.failWrite {
		return changeorder.Order{}, errStore
	}

	o, ok := s.orders[id]
	if !ok || o.Namespace() != w.Fence.Namespace {
		return changeorder.Order{}, changeorder.ErrNotFound
	}

	next, err := change(o)
	if err != nil {
		return changeorder.Order{}, err
	}

	s.orders[id] = next
	s.entries = append(s.entries, w.Entries...)
	s.writes++

	return next, nil
}

// countForeignEnd counts an end of the change order id with the fence of
// the namespace ns when the change order is of another namespace. It counts
// before each check of the store, so a test sees what the service sent.
func (s *fakeStore) countForeignEnd(id changeorder.ID, ns namespace.Name) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if o, ok := s.orders[id]; ok && o.Namespace() != ns {
		s.foreignEnds++
	}
}

// put stores o as it is, with no entry and no count of a write.
func (s *fakeStore) put(o changeorder.Order) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.orders[o.ID()] = o
	s.order = append(s.order, o.ID())
}

func (s *fakeStore) writeCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.writes
}

func (s *fakeStore) auditEntries() []audit.Entry {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.entries)
}

// fakeNamespaces holds the namespaces acme and other.
type fakeNamespaces struct {
	failList bool
}

func (f fakeNamespaces) Get(_ context.Context, name namespace.Name) (namespace.Namespace, error) {
	if name != "acme" && name != "other" && name != "third" {
		return namespace.Namespace{}, namespace.ErrNotFound
	}

	return namespaceOf(name), nil
}

// namespaceOf returns the namespace name of the tests.
func namespaceOf(name namespace.Name) namespace.Namespace {
	return namespace.Namespace{
		ID: namespace.ID("ns-" + string(name)), CreatedAt: t0(), Name: name, PrimaryInstallation: "test",
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
}

func (f fakeNamespaces) List(context.Context) ([]namespace.Namespace, error) {
	if f.failList {
		return nil, errStore
	}

	var out []namespace.Namespace

	for _, name := range []namespace.Name{"acme", "other", "third"} {
		out = append(out, namespaceOf(name))
	}

	return out, nil
}

// fakeUnits holds the units of the tests by their stable ID.
type fakeUnits map[string]coreinventory.Entry

func (f fakeUnits) GetUnit(_ context.Context, unitID string) (coreinventory.Entry, error) {
	e, ok := f[unitID]
	if !ok {
		return coreinventory.Entry{}, coreinventory.ErrUnitNotFound
	}

	return e, nil
}

// unitEntry returns the inventory entry of a workspace.
func unitEntry(ns namespace.Name, id, name string) coreinventory.Entry {
	return coreinventory.Entry{
		LastRelease: nil, ManualLock: nil, LastChanged: t0(), Namespace: ns, Tool: "opentofu", Name: name,
		UnitID: id, DisplayName: "", Status: "", ResourceCount: nil, Lock: nil, Collection: "", Labels: nil,
	}
}

// unitObject returns the unit reference of the workspace name of acme.
func unitObject(t *testing.T, id, name string) identity.Object {
	t.Helper()

	obj, err := identity.UnitObject("opentofu", "acme", name)
	if err != nil {
		t.Fatalf("UnitObject: %v", err)
	}

	return obj.WithUnitID(id)
}

// fakePeople maps a subject to its stored principal.
type fakePeople struct {
	mu   sync.Mutex
	recs map[string]principal.Principal
}

func (f *fakePeople) GetPrincipalBySubject(_ context.Context, subject string) (principal.Principal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	p, ok := f.recs[subject]
	if !ok {
		return principal.Principal{}, principal.ErrNotFound
	}

	return p, nil
}

func (f *fakePeople) set(subject, id string, kind principal.Kind) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.recs[subject] = principal.Principal{
		CreatedAt: t0(), UpdatedAt: t0(), DisabledAt: time.Time{}, ID: id, Subject: subject, DisplayName: subject,
		Kind: kind, Source: "", Namespace: "", GroupCount: 0, BreakGlass: false,
	}
}

// fakeAuthz allows the actions of its grants: a grant on a namespace allows
// the action on the namespace and on each of its units, a grant on a unit
// allows it on the unit. Every other check is a refusal.
type fakeAuthz struct {
	mu     sync.Mutex
	grants map[string][]identity.Object
	// fail makes each check of the action fail with an error that is not a
	// refusal.
	fail identity.Action
}

func grantKey(subject string, a identity.Action) string { return subject + "|" + string(a) }

func (f *fakeAuthz) Authorize(_ context.Context, p identity.Principal, a identity.Action, obj identity.Object) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if a == f.fail {
		return errStore
	}

	grants := f.grants[grantKey(p.Subject, a)]
	for i := range grants {
		if grants[i].String() == obj.String() || (grants[i].IsNamespace() && obj.Namespace() == grants[i].Namespace()) {
			return nil
		}
	}

	return &identity.DeniedError{Subject: p.Subject, Action: a, Object: obj}
}

func (f *fakeAuthz) ListObjects(_ context.Context, p identity.Principal, a identity.Action) (identity.Scope, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	s := identity.Scope{Namespaces: nil, Collections: nil, Units: nil, Principals: nil}

	grants := f.grants[grantKey(p.Subject, a)]
	for i := range grants {
		if grants[i].IsNamespace() {
			s.Namespaces = append(s.Namespaces, grants[i])
		} else {
			s.Units = append(s.Units, grants[i])
		}
	}

	return s, nil
}

func (f *fakeAuthz) grant(subject string, a identity.Action, objs ...identity.Object) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.grants[grantKey(subject, a)] = append(f.grants[grantKey(subject, a)], objs...)
}

func (f *fakeAuthz) revoke(subject string, a identity.Action, obj identity.Object) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.grants[grantKey(subject, a)] = slices.DeleteFunc(f.grants[grantKey(subject, a)], func(o identity.Object) bool {
		return o.String() == obj.String()
	})
}

// denial is one denial entry that the service wrote.
type denial struct {
	subject string
	action  identity.Action
	object  string
}

// fakeDenials records each denial.
type fakeDenials struct {
	mu  sync.Mutex
	all []denial
}

func (f *fakeDenials) Deny(_ context.Context, p identity.Principal, a identity.Action, obj identity.Object, _ string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.all = append(f.all, denial{subject: p.Subject, action: a, object: obj.String()})
}

func (f *fakeDenials) list() []denial {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.all)
}

// env is one service with its fakes. Alice is a person with each action on
// the namespace acme. The units ws-0 to ws-99 are workspaces of acme, ws-x
// is a workspace of other.
type env struct {
	svc     *changeordersvc.Service
	store   *fakeStore
	units   fakeUnits
	people  *fakePeople
	authz   *fakeAuthz
	denials *fakeDenials
	now     *clock
}

// clock is a clock that a test moves.
type clock struct {
	mu sync.Mutex
	at time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.at
}

func (c *clock) set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.at = at
}

const instanceID = "inst-test"

func newEnv(t *testing.T) *env {
	t.Helper()

	e := &env{
		svc: nil, store: newFakeStore(), units: fakeUnits{},
		people:  &fakePeople{mu: sync.Mutex{}, recs: map[string]principal.Principal{}},
		authz:   &fakeAuthz{mu: sync.Mutex{}, grants: map[string][]identity.Object{}, fail: ""},
		denials: &fakeDenials{mu: sync.Mutex{}, all: nil},
		now:     &clock{mu: sync.Mutex{}, at: t0()},
	}

	for i := range 100 {
		id := fmt.Sprintf("ws-%d", i)
		e.units[id] = unitEntry("acme", id, fmt.Sprintf("net-%d", i))
	}

	e.units["ws-x"] = unitEntry("other", "ws-x", "db")

	e.people.set("alice", "prn-alice", principal.KindPerson)
	e.people.set("bob", "prn-bob", principal.KindPerson)

	for _, a := range []identity.Action{
		identity.ActionNamespaceRead, identity.ActionChangeOrderRead, identity.ActionChangeOrderAuthor,
	} {
		e.authz.grant("alice", a, identity.NamespaceObject("acme"), identity.NamespaceObject("other"))
		e.authz.grant("bob", a, identity.NamespaceObject("acme"))
	}

	e.svc = e.newService(t, fakeNamespaces{failList: false})

	return e
}

func (e *env) newService(t *testing.T, ns changeordersvc.Namespaces) *changeordersvc.Service {
	t.Helper()

	svc, err := changeordersvc.NewService(changeordersvc.Config{
		Store: e.store, Namespaces: ns, Units: e.units, People: e.people, Authorizer: e.authz,
		Denials: e.denials, Instance: instanceID, Now: e.now.Now, Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	return svc
}

// person returns the principal of a person with subject.
func person(subject string) identity.Principal {
	return identity.Principal{
		Subject: subject, DisplayName: subject, Admin: false, TokenID: "tok-" + subject,
		TokenExpiresAt: time.Time{}, TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Kind: identity.KindPerson, Credential: identity.CredentialAccessToken, JobID: "",
	}
}

// allUnitIDs returns the IDs ws-0 to ws-99.
func allUnitIDs() []string {
	out := make([]string, 100)
	for i := range out {
		out[i] = fmt.Sprintf("ws-%d", i)
	}

	return out
}

// create creates a change order of the units as alice, and fails the test
// on an error.
func (e *env) create(t *testing.T, units ...string) changeorder.Order {
	t.Helper()

	o, err := e.svc.Create(t.Context(), person("alice"), "acme", changeordersvc.CreateInput{
		Title: "Rotate keys", Description: "Rotate the keys.", Units: units,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	return o
}
