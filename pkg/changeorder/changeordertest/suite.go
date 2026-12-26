package changeordertest

import (
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// RunStore runs each case of the suite against a new store of newStore.
// The store must also have the helper methods of the suite, which an
// adapter adds in its test: MakeNamespace, BumpFence, AddUnit, DeleteUnit,
// RemakeNamespace, DamageTitle and AuditEntries. A store without them fails
// each case.
func RunStore(t *testing.T, newStore func(t *testing.T) changeorder.Store) {
	t.Helper()

	cases := []struct {
		name string
		test func(t *testing.T, fx fixture)
	}{
		{"create and get", testCreateGet},
		{
			"create refuses a later state",
			testCreateNoninitial(func(r *changeorder.Record) { r.State = changeorder.StateInReview }),
		},
		{"create refuses a later revision", testCreateNoninitial(func(r *changeorder.Record) { r.Revision = 2 })},
		{"create refuses a later version", testCreateNoninitial(func(r *changeorder.Record) { r.Version = 2 })},
		{"get of an unknown ID", testGetUnknown},
		{"list with each filter", testListFilters},
		{"list in two pages", testListPages},
		{"list refuses a bad filter", testListBadFilter},
		{"list refuses a page token of another namespace", testListTokenOfOtherNamespace},
		{"create refuses a zero fence", testCreateZeroFence},
		{"create refuses a fence of another namespace", testCreateOtherFence},
		{"create refuses a stale fence", testCreateStaleFence},
		{"create refuses an audit entry of another namespace", testCreateOtherEntry},
		{"create refuses a unit ID of another namespace", testCreateUnitOfOtherNamespace},
		{"create refuses a deleted unit and an unknown unit alike", testCreateDeletedUnit},
		{"create refuses a 17th open change order of a unit", testLimitUnit},
		{"create refuses a 1001st open change order of a namespace", testLimitNamespace},
		{"close by an author", testClose},
		{"close refuses a fence of another namespace", testCloseOtherFence},
		{"close refuses a stale fence", testCloseStaleFence},
		{"close refuses a stale version", testCloseStaleVersion},
		{"close refuses a principal that is not an author", testCloseNotAuthor},
		{"close refuses an empty reason", testCloseNoReason},
		{"close refuses a terminal change order", testCloseTerminal},
		{"expiry before and after 30 days", testExpire},
		{"expiry refuses a fence of another namespace", testExpireOtherFence},
		{"expiry after a close reads its own version", testExpireAfterClose},
		{"a damaged row is not served", testDamagedRow},
		{"a namespace made again lists no old change order", testRemadeNamespace},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fx, ok := newStore(t).(fixture)
			if !ok {
				t.Fatal("the store has not got the helper methods of the suite")
			}

			tc.test(t, fx)
		})
	}
}

func testCreateNoninitial(change func(*changeorder.Record)) func(*testing.T, fixture) {
	return func(t *testing.T, fx fixture) {
		t.Helper()

		f := fx.MakeNamespace(t, acme)
		unit := fx.AddUnit(t, acme, toolPulumi, "net")
		w := changeorder.Fenced{Fence: f, Entries: []audit.Entry{entry(acme, actionCreate)}}
		initial := newOrder(t, acme, "Rotate keys", alice(), unit)
		r := initial.Record()
		change(&r)

		o, err := changeorder.Restore(r)
		if err != nil {
			t.Fatalf("Restore: %v", err)
		}

		before := observe(t, fx, acme)
		got, err := fx.CreateChangeOrder(t.Context(), o, w)
		wantErr(t, "Create", err, changeorder.ErrInvalid)
		if got.ID() != "" {
			t.Fatal("Create returned an ID on failure")
		}

		unchanged(t, fx, acme, before)

		const statusOK = 200

		ref := idempotency.Ref{Principal: "prn-alice", Method: "POST", Path: "/co", Key: "key-create"}
		c := idempotency.NewCompletion(ref, "pending", func(any) (idempotency.Answer, error) {
			t.Error("Create built an answer on failure")
			return idempotency.Answer{Status: statusOK, Headers: nil, Body: []byte("planning")}, nil
		})

		_, err = fx.CreateChangeOrder(idempotency.WithCompletion(t.Context(), c), o, w)
		wantErr(t, "keyed Create", err, changeorder.ErrInvalid)
		if c.Stored() {
			t.Fatal("Create stored an answer on failure")
		}

		_, err = fx.GetChangeOrder(t.Context(), o.ID())
		wantErr(t, "Get", err, changeorder.ErrNotFound)
		unchanged(t, fx, acme, before)

		// The same ID and units still work with the initial order.
		create(t, fx, initial, f)
	}
}

func testCreateGet(t *testing.T, fx fixture) {
	t.Helper()

	f := fx.MakeNamespace(t, acme)
	net := fx.AddUnit(t, acme, toolPulumi, "net")
	db := fx.AddUnit(t, acme, toolOpenTofu, "db")

	o := newOrder(t, acme, "Rotate keys", alice(), net, db)

	got := create(t, fx, o, f)
	if got.ID() != o.ID() || got.State() != changeorder.StatePlanning || got.Version() != 1 {
		t.Fatalf("Create = %s %s %d", got.ID(), got.State(), got.Version())
	}

	read, err := fx.GetChangeOrder(t.Context(), o.ID())
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	sameOrder(t, read, o)

	if n := countAction(t, fx, actionCreate); n != 1 {
		t.Fatalf("create entries = %d, want 1", n)
	}
}

// sameOrder fails the test when got and want differ in a stored field.
func sameOrder(t *testing.T, got, want changeorder.Order) {
	t.Helper()

	if got.ID() != want.ID() || got.Namespace() != want.Namespace() || got.Title() != want.Title() ||
		got.Description() != want.Description() || got.Creator() != want.Creator() {
		t.Fatalf("read %+v, want %+v", got, want)
	}

	sameMeta(t, got, want)
	sameUnits(t, got.Current(), want.Current())

	gc, gok := got.Closure()
	wc, wok := want.Closure()

	if gok != wok || gc.Reason != wc.Reason || gc.By != wc.By || !gc.At.Equal(wc.At) {
		t.Fatalf("closure %+v %v, want %+v %v", gc, gok, wc, wok)
	}
}

// sameMeta fails the test when the state, the version or the times of got
// and want differ.
func sameMeta(t *testing.T, got, want changeorder.Order) {
	t.Helper()

	if got.State() != want.State() || got.Version() != want.Version() || !got.CreatedAt().Equal(want.CreatedAt()) ||
		!got.UpdatedAt().Equal(want.UpdatedAt()) {
		t.Fatalf("read %+v, want %+v", got, want)
	}
}

// sameUnits fails the test when the revisions got and want differ.
func sameUnits(t *testing.T, got, want changeorder.Revision) {
	t.Helper()

	gu, wu := got.Units(), want.Units()
	if got.Number() != want.Number() || len(gu) != len(wu) {
		t.Fatalf("revision %d with %d units, want %d with %d", got.Number(), len(gu), want.Number(), len(wu))
	}

	for i := range gu {
		if gu[i].String() != wu[i].String() || gu[i].UnitID() != wu[i].UnitID() {
			t.Fatalf("unit %d = %s (%s), want %s (%s)", i, gu[i], gu[i].UnitID(), wu[i], wu[i].UnitID())
		}
	}
}

func testGetUnknown(t *testing.T, fx fixture) {
	t.Helper()

	fx.MakeNamespace(t, acme)

	_, err := fx.GetChangeOrder(t.Context(), changeorder.NewID())
	wantErr(t, "Get of an unknown ID", err, changeorder.ErrNotFound)
}

func testListFilters(t *testing.T, fx fixture) {
	t.Helper()

	f := fx.MakeNamespace(t, acme)
	net := fx.AddUnit(t, acme, toolPulumi, "net")
	db := fx.AddUnit(t, acme, toolOpenTofu, "db")
	bob := person("prn-bob", "bob")

	a := create(t, fx, newOrder(t, acme, "A", alice(), net), f)
	b := create(t, fx, newOrder(t, acme, "B", bob, db), f)
	c := create(t, fx, newOrder(t, acme, "C", alice(), net, db), f)

	closed, err := fx.CloseChangeOrder(
		t.Context(),
		c.ID(),
		changeorder.Closure{By: alice(), Reason: reasonDone, At: t0()},
		1,
		changeorder.Fenced{Fence: f, Entries: []audit.Entry{entry(acme, actionClose)}},
	)
	if err != nil {
		t.Fatalf("Close: %v", err)
	}

	cases := []struct {
		name string
		q    changeorder.Filter
		want []changeorder.ID
	}{
		{"no filter", filter(acme), []changeorder.ID{a.ID(), b.ID(), closed.ID()}},
		{"state planning", withStates(filter(acme), changeorder.StatePlanning), []changeorder.ID{a.ID(), b.ID()}},
		{"state closed", withStates(filter(acme), changeorder.StateClosed), []changeorder.ID{closed.ID()}},
		{"unit net", withUnit(filter(acme), net.UnitID()), []changeorder.ID{a.ID(), closed.ID()}},
		{"author bob", withAuthor(filter(acme), "prn-bob"), []changeorder.ID{b.ID()}},
		{"author nobody", withAuthor(filter(acme), "prn-nobody"), nil},
	}

	for i := range cases {
		tc := &cases[i]

		page, err := fx.ListChangeOrders(t.Context(), tc.q)
		if err != nil {
			t.Fatalf("%s: List: %v", tc.name, err)
		}

		got := ids(page.Orders)
		if fmt.Sprint(got) != fmt.Sprint(sorted(tc.want, page.Orders)) || len(got) != len(tc.want) {
			t.Fatalf("%s: List = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// sorted returns want in the order of the list: the orders of the suite
// have the same create time, so the list sorts them by ID.
func sorted(want []changeorder.ID, _ []changeorder.Order) []changeorder.ID {
	out := append([]changeorder.ID(nil), want...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}

	return out
}

func ids(orders []changeorder.Order) []changeorder.ID {
	out := make([]changeorder.ID, 0, len(orders))
	for i := range orders {
		out = append(out, orders[i].ID())
	}

	return out
}

func filter(ns namespace.Name) changeorder.Filter {
	return changeorder.Filter{Namespace: ns, States: nil, Unit: "", Author: "", PageSize: 0, PageToken: ""}
}

func withStates(q changeorder.Filter, s ...changeorder.State) changeorder.Filter {
	q.States = s

	return q
}

func withUnit(q changeorder.Filter, unitID string) changeorder.Filter {
	q.Unit = unitID

	return q
}

func withAuthor(q changeorder.Filter, id string) changeorder.Filter {
	q.Author = id

	return q
}

func testListPages(t *testing.T, fx fixture) {
	t.Helper()

	f := fx.MakeNamespace(t, acme)
	net := fx.AddUnit(t, acme, toolPulumi, "net")

	const orderCount = 3

	want := make([]changeorder.ID, 0, orderCount)

	for i := range orderCount {
		o := create(t, fx, newOrder(t, acme, fmt.Sprintf("Order %d", i), alice(), net), f)
		want = append(want, o.ID())
	}

	q := filter(acme)
	q.PageSize = 2

	first, err := fx.ListChangeOrders(t.Context(), q)
	if err != nil || len(first.Orders) != 2 || first.NextPageToken == "" {
		t.Fatalf("first page = %d orders, token %q, %v", len(first.Orders), first.NextPageToken, err)
	}

	q.PageToken = first.NextPageToken

	second, err := fx.ListChangeOrders(t.Context(), q)
	if err != nil || len(second.Orders) != 1 || second.NextPageToken != "" {
		t.Fatalf("second page = %d orders, token %q, %v", len(second.Orders), second.NextPageToken, err)
	}

	got := append(ids(first.Orders), ids(second.Orders)...)
	if fmt.Sprint(got) != fmt.Sprint(sorted(want, nil)) {
		t.Fatalf("pages = %v, want %v", got, sorted(want, nil))
	}
}

func testListBadFilter(t *testing.T, fx fixture) {
	t.Helper()

	fx.MakeNamespace(t, acme)

	big := filter(acme)
	big.PageSize = changeorder.MaxPageSize + 1

	forged := filter(acme)
	forged.PageToken = "not-a-token"

	forged2 := filter(acme)
	forged2.PageToken = changeorder.Cursor{NamespaceID: "", CreatedAtMs: 1, ID: changeorder.NewID()}.PageToken()

	cases := map[string]changeorder.Filter{
		"page size of 101":        big,
		"forged page token":       forged,
		"token with no namespace": forged2,
		"unknown state":           withStates(filter(acme), "merged"),
		"no namespace":            filter(""),
	}

	for name, q := range cases {
		_, err := fx.ListChangeOrders(t.Context(), q)
		wantErr(t, name, err, changeorder.ErrInvalid)
	}
}

func testListTokenOfOtherNamespace(t *testing.T, fx fixture) {
	t.Helper()

	fa := fx.MakeNamespace(t, acme)
	fb := fx.MakeNamespace(t, beta)
	ua := fx.AddUnit(t, acme, toolPulumi, "net")
	ub := fx.AddUnit(t, beta, toolPulumi, "net")

	for i := range 2 {
		create(t, fx, newOrder(t, acme, fmt.Sprintf("A%d", i), alice(), ua), fa)
		create(t, fx, newOrder(t, beta, fmt.Sprintf("B%d", i), alice(), ub), fb)
	}

	q := filter(acme)
	q.PageSize = 1

	page, err := fx.ListChangeOrders(t.Context(), q)
	if err != nil || page.NextPageToken == "" {
		t.Fatalf("List(acme) = token %q, %v", page.NextPageToken, err)
	}

	qb := filter(beta)
	qb.PageToken = page.NextPageToken

	_, err = fx.ListChangeOrders(t.Context(), qb)
	wantErr(t, "List(beta) with a token of acme", err, changeorder.ErrInvalid)
}

func testCreateZeroFence(t *testing.T, fx fixture) {
	t.Helper()

	fx.MakeNamespace(t, acme)
	net := fx.AddUnit(t, acme, toolPulumi, "net")
	before := observe(t, fx, acme)

	_, err := fx.CreateChangeOrder(
		t.Context(),
		newOrder(t, acme, "A", alice(), net),
		changeorder.Fenced{
			Fence:   namespace.Fence{Namespace: "", FailoverVersion: 0},
			Entries: []audit.Entry{entry(acme, actionCreate)},
		},
	)
	wantErr(t, "Create with a zero fence", err, changeorder.ErrInvalid)
	unchanged(t, fx, acme, before)
}

func testCreateOtherFence(t *testing.T, fx fixture) {
	t.Helper()

	fx.MakeNamespace(t, acme)
	fb := fx.MakeNamespace(t, beta)
	net := fx.AddUnit(t, acme, toolPulumi, "net")
	before := observe(t, fx, acme)

	_, err := fx.CreateChangeOrder(
		t.Context(),
		newOrder(t, acme, "A", alice(), net),
		changeorder.Fenced{Fence: fb, Entries: []audit.Entry{entry(acme, actionCreate)}},
	)
	wantErr(t, "Create with the fence of beta", err, changeorder.ErrInvalid)
	unchanged(t, fx, acme, before)
}

func testCreateStaleFence(t *testing.T, fx fixture) {
	t.Helper()

	stale := fx.MakeNamespace(t, acme)
	fx.BumpFence(t, acme)
	net := fx.AddUnit(t, acme, toolPulumi, "net")
	before := observe(t, fx, acme)

	_, err := fx.CreateChangeOrder(
		t.Context(),
		newOrder(t, acme, "A", alice(), net),
		changeorder.Fenced{Fence: stale, Entries: []audit.Entry{entry(acme, actionCreate)}},
	)
	wantErr(t, "Create with a stale fence", err, namespace.ErrFenced)
	unchanged(t, fx, acme, before)
}

func testCreateOtherEntry(t *testing.T, fx fixture) {
	t.Helper()

	f := fx.MakeNamespace(t, acme)
	fx.MakeNamespace(t, beta)
	net := fx.AddUnit(t, acme, toolPulumi, "net")
	before := observe(t, fx, acme)
	beforeB := observe(t, fx, beta)

	_, err := fx.CreateChangeOrder(
		t.Context(),
		newOrder(t, acme, "A", alice(), net),
		changeorder.Fenced{Fence: f, Entries: []audit.Entry{entry(acme, actionCreate), entry(beta, actionCreate)}},
	)
	wantErr(t, "Create with an entry of beta", err, changeorder.ErrInvalid)
	unchanged(t, fx, acme, before)
	unchanged(t, fx, beta, beforeB)

	_, err = fx.CreateChangeOrder(
		t.Context(),
		newOrder(t, acme, "A", alice(), net),
		changeorder.Fenced{Fence: f, Entries: nil},
	)
	wantErr(t, "Create with no entry", err, changeorder.ErrInvalid)
	unchanged(t, fx, acme, before)
}

// unitWithID returns the reference of tool and name in ns with the unit ID
// of other: a reference that names acme with the ID of a unit of beta.
func unitWithID(t *testing.T, ns namespace.Name, tool, name string, other identity.Object) identity.Object {
	t.Helper()

	u, err := identity.UnitObject(tool, ns, name)
	if err != nil {
		t.Fatalf("UnitObject: %v", err)
	}

	return u.WithUnitID(other.UnitID())
}

func testCreateUnitOfOtherNamespace(t *testing.T, fx fixture) {
	t.Helper()

	f := fx.MakeNamespace(t, acme)
	fx.MakeNamespace(t, beta)
	ub := fx.AddUnit(t, beta, toolPulumi, "net")
	before := observe(t, fx, acme)

	// The reference names acme, so the domain check passes. Only the store
	// knows that the unit ID is a unit of beta.
	forged := unitWithID(t, acme, toolPulumi, "net", ub)

	_, err := fx.CreateChangeOrder(
		t.Context(),
		newOrder(t, acme, "A", alice(), forged),
		changeorder.Fenced{Fence: f, Entries: []audit.Entry{entry(acme, actionCreate)}},
	)
	wantErr(t, "Create with a unit ID of beta", err, changeorder.ErrInvalid)
	unchanged(t, fx, acme, before)
}

func testCreateDeletedUnit(t *testing.T, fx fixture) {
	t.Helper()

	f := fx.MakeNamespace(t, acme)
	gone := fx.AddUnit(t, acme, toolPulumi, "gone")
	fx.DeleteUnit(t, gone)

	other := fx.AddUnit(t, acme, toolPulumi, "other")
	unknown := unitWithID(t, acme, toolPulumi, "nothing", other)
	unknown = unknown.WithUnitID("unit-that-does-not-exist")

	// A reference whose name differs from the inventory row of its ID.
	renamed := unitWithID(t, acme, toolPulumi, "renamed", other)

	before := observe(t, fx, acme)

	bad := []struct {
		name string
		u    identity.Object
	}{{"deleted", gone}, {"unknown", unknown}}

	messages := make([]string, 0, len(bad))

	for i := range bad {
		name, u := bad[i].name, bad[i].u
		_, err := fx.CreateChangeOrder(
			t.Context(),
			newOrder(t, acme, "A", alice(), u),
			changeorder.Fenced{Fence: f, Entries: []audit.Entry{entry(acme, actionCreate)}},
		)
		wantErr(t, "Create with a "+name+" unit", err, changeorder.ErrInvalid)

		messages = append(messages, err.Error())
	}

	if messages[0] != messages[1] {
		t.Fatalf("a deleted and an unknown unit answer differently: %q and %q", messages[0], messages[1])
	}

	_, err := fx.CreateChangeOrder(
		t.Context(),
		newOrder(t, acme, "A", alice(), renamed),
		changeorder.Fenced{Fence: f, Entries: []audit.Entry{entry(acme, actionCreate)}},
	)
	wantErr(t, "Create with a reference that does not match its unit ID", err, changeorder.ErrInvalid)
	unchanged(t, fx, acme, before)
}

func testLimitUnit(t *testing.T, fx fixture) {
	t.Helper()

	f := fx.MakeNamespace(t, acme)
	net := fx.AddUnit(t, acme, toolPulumi, "net")

	for i := range changeorder.MaxOpenPerUnit {
		create(t, fx, newOrder(t, acme, fmt.Sprintf("Order %d", i), alice(), net), f)
	}

	before := observe(t, fx, acme)

	_, err := fx.CreateChangeOrder(
		t.Context(),
		newOrder(t, acme, "One more", alice(), net),
		changeorder.Fenced{Fence: f, Entries: []audit.Entry{entry(acme, actionCreate)}},
	)
	wantErr(t, "Create of a 17th open change order of a unit", err, changeorder.ErrLimit)

	before.orders = observe(t, fx, acme).orders
	unchanged(t, fx, acme, before)

	// A closed change order does not count.
	page, err := fx.ListChangeOrders(t.Context(), filter(acme))
	if err != nil || len(page.Orders) == 0 {
		t.Fatalf("List: %v", err)
	}

	first := page.Orders[0]

	_, err = fx.CloseChangeOrder(
		t.Context(),
		first.ID(),
		changeorder.Closure{By: alice(), Reason: reasonDone, At: t0()},
		first.Version(),
		changeorder.Fenced{Fence: f, Entries: []audit.Entry{entry(acme, actionClose)}},
	)
	if err != nil {
		t.Fatalf("Close: %v", err)
	}

	create(t, fx, newOrder(t, acme, "After a close", alice(), net), f)
}

func testLimitNamespace(t *testing.T, fx fixture) {
	t.Helper()

	f := fx.MakeNamespace(t, acme)

	const unitCount = 100

	units := make([]identity.Object, unitCount)
	for i := range units {
		units[i] = fx.AddUnit(t, acme, toolPulumi, fmt.Sprintf("u%d", i))
	}

	for i := range changeorder.MaxOpenPerNamespace {
		create(t, fx, newOrder(t, acme, fmt.Sprintf("Order %d", i), alice(), units[i%unitCount]), f)
	}

	entries := len(fx.AuditEntries(t, acme))

	_, err := fx.CreateChangeOrder(
		t.Context(),
		newOrder(t, acme, "One more", alice(), units[0]),
		changeorder.Fenced{Fence: f, Entries: []audit.Entry{entry(acme, actionCreate)}},
	)
	wantErr(t, "Create of a 1001st open change order", err, changeorder.ErrLimit)

	if got := len(fx.AuditEntries(t, acme)); got != entries {
		t.Fatalf("entries = %d after a refused create, want %d", got, entries)
	}
}

// closeArgs are the arguments of one close of the suite.
type closeArgs struct {
	id      changeorder.ID
	by      changeorder.Actor
	reason  string
	version int64
	f       namespace.Fence
}

// closeOf closes the change order with the version and the fence of a.
func closeOf(t *testing.T, fx fixture, a closeArgs) (changeorder.Order, error) {
	t.Helper()

	return fx.CloseChangeOrder(
		t.Context(),
		a.id,
		changeorder.Closure{By: a.by, Reason: a.reason, At: t0().Add(time.Hour)},
		a.version,
		changeorder.Fenced{Fence: a.f, Entries: []audit.Entry{entry(a.f.Namespace, actionClose)}},
	)
}

// reasonDone is the reason of each close of the suite that ends a test
// setup.
const reasonDone = "Done."

// staleVersion is a version that no change order of the suite has.
const staleVersion = 7

// closedVersion is the version of a change order after one close.
const closedVersion = 2

// oneOrder makes acme with one unit and one stored change order.
func oneOrder(t *testing.T, fx fixture) (changeorder.Order, namespace.Fence) {
	t.Helper()

	f := fx.MakeNamespace(t, acme)
	net := fx.AddUnit(t, acme, toolPulumi, "net")

	return create(t, fx, newOrder(t, acme, "Rotate keys", alice(), net), f), f
}

func testClose(t *testing.T, fx fixture) {
	t.Helper()

	o, f := oneOrder(t, fx)

	got, err := closeOf(t, fx, closeArgs{id: o.ID(), by: alice(), reason: "Not needed.", version: 1, f: f})
	if err != nil {
		t.Fatalf("Close: %v", err)
	}

	read, err := fx.GetChangeOrder(t.Context(), o.ID())
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	sameOrder(t, read, got)

	if read.State() != changeorder.StateClosed || read.Version() != 2 {
		t.Fatalf("closed order = %s %d", read.State(), read.Version())
	}

	if n := countAction(t, fx, actionClose); n != 1 {
		t.Fatalf("close entries = %d, want 1", n)
	}
}

func testCloseOtherFence(t *testing.T, fx fixture) {
	t.Helper()

	o, _ := oneOrder(t, fx)
	fb := fx.MakeNamespace(t, beta)
	before := observe(t, fx, acme)
	beforeB := observe(t, fx, beta)

	_, err := closeOf(t, fx, closeArgs{id: o.ID(), by: alice(), reason: "x", version: 1, f: fb})
	wantErr(t, "Close with the fence of beta", err, changeorder.ErrNotFound)
	unchanged(t, fx, acme, before)
	unchanged(t, fx, beta, beforeB)
}

func testCloseStaleFence(t *testing.T, fx fixture) {
	t.Helper()

	o, stale := oneOrder(t, fx)
	fx.BumpFence(t, acme)
	before := observe(t, fx, acme)

	_, err := closeOf(t, fx, closeArgs{id: o.ID(), by: alice(), reason: "x", version: 1, f: stale})
	wantErr(t, "Close with a stale fence", err, namespace.ErrFenced)
	unchanged(t, fx, acme, before)
}

func testCloseStaleVersion(t *testing.T, fx fixture) {
	t.Helper()

	o, f := oneOrder(t, fx)
	before := observe(t, fx, acme)

	_, err := closeOf(t, fx, closeArgs{id: o.ID(), by: alice(), reason: "x", version: staleVersion, f: f})
	wantErr(t, "Close with a stale version", err, changeorder.ErrConflict)
	unchanged(t, fx, acme, before)
}

func testCloseNotAuthor(t *testing.T, fx fixture) {
	t.Helper()

	o, f := oneOrder(t, fx)
	before := observe(t, fx, acme)

	_, err := closeOf(t, fx, closeArgs{id: o.ID(), by: person("prn-mallory", "alice"), reason: "x", version: 1, f: f})
	wantErr(t, "Close by a principal with the subject of the author", err, changeorder.ErrNotAuthor)
	unchanged(t, fx, acme, before)
}

func testCloseNoReason(t *testing.T, fx fixture) {
	t.Helper()

	o, f := oneOrder(t, fx)
	before := observe(t, fx, acme)

	_, err := closeOf(t, fx, closeArgs{id: o.ID(), by: alice(), reason: "", version: 1, f: f})
	wantErr(t, "Close with no reason", err, changeorder.ErrReasonRequired)
	unchanged(t, fx, acme, before)
}

func testCloseTerminal(t *testing.T, fx fixture) {
	t.Helper()

	o, f := oneOrder(t, fx)

	if _, err := closeOf(t, fx, closeArgs{id: o.ID(), by: alice(), reason: "x", version: 1, f: f}); err != nil {
		t.Fatalf("Close: %v", err)
	}

	before := observe(t, fx, acme)

	_, err := closeOf(t, fx, closeArgs{id: o.ID(), by: alice(), reason: "again", version: closedVersion, f: f})
	wantErr(t, "Close of a closed change order", err, changeorder.ErrFinished)
	unchanged(t, fx, acme, before)
}

func expireOf(
	t *testing.T,
	fx fixture,
	id changeorder.ID,
	now time.Time,
	f namespace.Fence,
) (changeorder.Order, error) {
	t.Helper()

	return fx.ExpireChangeOrder(
		t.Context(),
		id,
		now,
		changeorder.Fenced{Fence: f, Entries: []audit.Entry{entry(f.Namespace, actionExpire)}},
	)
}

func testExpire(t *testing.T, fx fixture) {
	t.Helper()

	o, f := oneOrder(t, fx)
	before := observe(t, fx, acme)

	_, err := expireOf(t, fx, o.ID(), t0().Add(29*24*time.Hour), f)
	wantErr(t, "Expire after 29 days", err, changeorder.ErrTransition)
	unchanged(t, fx, acme, before)

	got, err := expireOf(t, fx, o.ID(), t0().Add(changeorder.DefaultIdleTimeout), f)
	if err != nil {
		t.Fatalf("Expire after 30 days: %v", err)
	}

	read, err := fx.GetChangeOrder(t.Context(), o.ID())
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	sameOrder(t, read, got)

	if read.State() != changeorder.StateExpired || countAction(t, fx, actionExpire) != 1 {
		t.Fatalf("expired order = %s, %d expiry entries", read.State(), countAction(t, fx, actionExpire))
	}

	_, err = expireOf(t, fx, o.ID(), t0().Add(changeorder.DefaultIdleTimeout+changeorder.DefaultIdleTimeout), f)
	wantErr(t, "Expire of an expired change order", err, changeorder.ErrFinished)
}

func testExpireOtherFence(t *testing.T, fx fixture) {
	t.Helper()

	o, _ := oneOrder(t, fx)
	fb := fx.MakeNamespace(t, beta)
	before := observe(t, fx, acme)

	_, err := expireOf(t, fx, o.ID(), t0().Add(changeorder.DefaultIdleTimeout), fb)
	wantErr(t, "Expire with the fence of beta", err, changeorder.ErrNotFound)
	unchanged(t, fx, acme, before)
}

func testExpireAfterClose(t *testing.T, fx fixture) {
	t.Helper()

	o, f := oneOrder(t, fx)

	// The expiry read the idle change order at version 1 in a list. A close
	// comes between that read and the expiry.
	page, err := fx.ListChangeOrders(t.Context(), filter(acme))
	if err != nil || len(page.Orders) != 1 || page.Orders[0].Version() != 1 {
		t.Fatalf("List: %v", err)
	}

	_, closeErr := closeOf(t, fx, closeArgs{id: o.ID(), by: alice(), reason: reasonDone, version: 1, f: f})
	if closeErr != nil {
		t.Fatalf("Close: %v", closeErr)
	}

	_, err = expireOf(t, fx, o.ID(), t0().Add(changeorder.DefaultIdleTimeout+time.Hour), f)
	wantErr(t, "Expire after a close", err, changeorder.ErrFinished)

	read, err := fx.GetChangeOrder(t.Context(), o.ID())
	if err != nil || read.State() != changeorder.StateClosed {
		t.Fatalf("Get = %s, %v", read.State(), err)
	}

	if n := countAction(t, fx, actionExpire); n != 0 {
		t.Fatalf("expiry entries = %d, want 0", n)
	}
}

func testDamagedRow(t *testing.T, fx fixture) {
	t.Helper()

	o, _ := oneOrder(t, fx)
	fx.DamageTitle(t, o.ID())

	got, err := fx.GetChangeOrder(t.Context(), o.ID())
	wantErr(t, "Get of a damaged row", err, changeorder.ErrInvalid)

	if got.Title() != "" || got.ID() != "" {
		t.Fatalf("Get served a damaged row: %+v", got)
	}

	_, err = fx.ListChangeOrders(t.Context(), filter(acme))
	wantErr(t, "List with a damaged row", err, changeorder.ErrInvalid)
}

func testRemadeNamespace(t *testing.T, fx fixture) {
	t.Helper()

	old, _ := oneOrder(t, fx)

	f := fx.RemakeNamespace(t, acme)

	page, err := fx.ListChangeOrders(t.Context(), filter(acme))
	if err != nil {
		t.Fatalf("List: %v", err)
	}

	if len(page.Orders) != 0 {
		t.Fatalf("the new namespace lists %v of the old one", ids(page.Orders))
	}

	_, closeErr := closeOf(t, fx, closeArgs{id: old.ID(), by: alice(), reason: "x", version: 1, f: f})
	if closeErr == nil {
		t.Fatal("a close with the fence of the new namespace closed a change order of the old one")
	}

	net := fx.AddUnit(t, acme, toolPulumi, "net")
	create(t, fx, newOrder(t, acme, "New", alice(), net), f)

	page, err = fx.ListChangeOrders(t.Context(), filter(acme))
	if err != nil || len(page.Orders) != 1 || page.Orders[0].ID() == old.ID() {
		t.Fatalf("List after a create = %v, %v", ids(page.Orders), err)
	}
}
