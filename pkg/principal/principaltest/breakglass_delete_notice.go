package principaltest

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

// Accounts of the delete notice suite.
const (
	deleteAccount      = "prn-delete-a"
	deleteOther        = "prn-delete-b"
	deleteNsAccount    = "prn-notice-a"
	deleteNsOther      = "prn-notice-b"
	deleteOtherNs      = namespace.Name("delete-other")
	deleteNoticeActor  = "prn-actor"
	deleteNoticeOpName = "operator"
)

// deleteNoticeFixture holds two working break-glass accounts of the
// installation, two of the namespace countNamespace and the actor.
type deleteNoticeFixture struct {
	s     workingBreakGlassStore
	port  principal.BreakGlassNoticeStore
	out   notify.Outbox
	scope notify.Scope
}

// deleteNoticeCase is one row of RunBreakGlassDeleteNoticeStore. call runs
// the delete; want is its error, nil for a stored delete.
type deleteNoticeCase struct {
	call    func(t *testing.T, f *deleteNoticeFixture) error
	name    string
	target  string
	ns      namespace.Name
	want    error
	working string
}

// RunBreakGlassDeleteNoticeStore checks the two delete-with-notice methods of
// principal.BreakGlassNoticeStore: the delete, its audit entry and its
// notices commit together, and each refusal stores nothing.
func RunBreakGlassDeleteNoticeStore(t *testing.T, open func(t *testing.T) (principal.Store, notify.Outbox)) {
	t.Helper()

	for _, tc := range deleteNoticeCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s, out := open(t)
			f := deleteNoticeFixtureOf(t, s, out)
			f.check(t, tc)
		})
	}

	t.Run("plain delete refuses break-glass", func(t *testing.T) {
		t.Parallel()

		s, out := open(t)
		f := deleteNoticeFixtureOf(t, s, out)
		testPlainDeleteRefusesBreakGlass(t, &f)
	})
}

func deleteNoticeCases() []deleteNoticeCase {
	server := func(id string, change func(e *audit.Entry, n *notify.Notification)) func(*testing.T, *deleteNoticeFixture) error {
		return func(t *testing.T, f *deleteNoticeFixture) error {
			t.Helper()

			e, n := deleteNotice(t, id, audit.ServerScope)
			if change != nil {
				change(&e, &n)
			}

			return f.port.DeleteBreakGlassWithNotice(t.Context(), id, e, n)
		}
	}
	inNs := func(id string, fence namespace.Fence) func(*testing.T, *deleteNoticeFixture) error {
		return func(t *testing.T, f *deleteNoticeFixture) error {
			t.Helper()

			e, n := deleteNotice(t, id, fence.Namespace)

			return f.port.DeleteNamespaceBreakGlassWithNotice(t.Context(), id, fence, e, n)
		}
	}

	acme, other := fenceOf(countNamespace), fenceOf(deleteOtherNs)
	stale := namespace.Fence{Namespace: countNamespace, FailoverVersion: 2}
	badTarget := server(deleteAccount, func(_ *audit.Entry, n *notify.Notification) {
		n.Attributes[principal.NoticeAttrPrincipalID] = "prn-other"
	})
	disableType := server(
		deleteAccount,
		func(_ *audit.Entry, n *notify.Notification) { n.Type = notify.BreakGlassDisabled },
	)
	withChanges := server(deleteAccount, func(e *audit.Entry, _ *notify.Notification) {
		e.Changes = []audit.Change{
			{Key: principal.NoticeAttrWorkingRemaining, New: "9", Old: nil, Layer: "", TakesEffect: ""},
		}
	})

	staleActor := func(t *testing.T, f *deleteNoticeFixture) error {
		t.Helper()

		e, _ := deleteNotice(t, deleteAccount, audit.ServerScope)

		n, err := principal.BreakGlassDeleteNotice(deleteAccount, "person", "prn-replaced", e.At)
		if err != nil {
			t.Fatal(err)
		}

		return f.port.DeleteBreakGlassWithNotice(t.Context(), deleteAccount, e, n)
	}
	disabledActor := func(t *testing.T, f *deleteNoticeFixture) error {
		t.Helper()

		e := entry()
		e.Object = principal.Ref(deleteNoticeActor)

		if err := f.s.DisablePrincipal(t.Context(), deleteNoticeActor, e); err != nil {
			t.Fatal(err)
		}

		return server(deleteAccount, nil)(t, f)
	}

	return []deleteNoticeCase{
		noticeRow(
			rowKey{name: "stale actor", target: deleteAccount, ns: ""},
			principal.ErrBreakGlassActorRefused,
			"",
			staleActor,
		),
		noticeRow(
			rowKey{name: "disabled actor", target: deleteAccount, ns: ""},
			principal.ErrBreakGlassActorRefused,
			"",
			disabledActor,
		),
		noticeRow(
			rowKey{name: "empty fence", target: deleteNsAccount, ns: countNamespace},
			principal.ErrInvalid,
			"",
			inNs(deleteNsAccount, namespace.Fence{Namespace: "", FailoverVersion: 1}),
		),
		noticeRow(rowKey{name: "commit", target: deleteAccount, ns: ""}, nil, "1", server(deleteAccount, nil)),
		noticeRow(
			rowKey{name: "commit namespace", target: deleteNsAccount, ns: countNamespace},
			nil,
			"1",
			inNs(deleteNsAccount, acme),
		),
		noticeRow(
			rowKey{name: "floor", target: deleteOther, ns: ""},
			principal.ErrNoWorkingBreakGlass,
			"",
			lastDelete(server(deleteOther, nil)),
		),
		noticeRow(
			rowKey{name: "namespace floor", target: deleteNsOther, ns: countNamespace},
			principal.ErrNoWorkingBreakGlass,
			"",
			lastNamespaceDelete(inNs(deleteNsOther, acme)),
		),
		noticeRow(
			rowKey{name: "object check", target: "prn-delete-plain", ns: ""},
			principal.ErrNotBreakGlass,
			"",
			server("prn-delete-plain", nil),
		),
		noticeRow(rowKey{name: "invalid notice", target: deleteAccount, ns: ""}, notify.ErrInvalid, "", badTarget),
		noticeRow(rowKey{name: "disable type", target: deleteAccount, ns: ""}, notify.ErrInvalid, "", disableType),
		noticeRow(
			rowKey{name: "entry with changes", target: deleteAccount, ns: ""},
			notify.ErrInvalid,
			"",
			withChanges,
		),
		noticeRow(
			rowKey{name: "dedupe key held", target: deleteAccount, ns: ""},
			principal.ErrBreakGlassNoticeFailed,
			"",
			heldDedupe(deleteAccount),
		),
		noticeRow(
			rowKey{name: "disabled account", target: deleteOther, ns: ""},
			nil,
			"1",
			disabledDelete(server(deleteOther, nil)),
		),
		noticeRow(
			rowKey{name: "namespace account through the installation", target: deleteNsAccount, ns: countNamespace},
			principal.ErrInvalid,
			"",
			server(deleteNsAccount, nil),
		),
		noticeRow(
			rowKey{name: "installation account through a namespace", target: deleteAccount, ns: ""},
			principal.ErrInvalid,
			"",
			inNs(deleteAccount, acme),
		),
		noticeRow(
			rowKey{name: "fence of another namespace", target: deleteNsAccount, ns: countNamespace},
			principal.ErrInvalid,
			"",
			inNs(deleteNsAccount, other),
		),
		noticeRow(
			rowKey{name: "stale fence", target: deleteNsAccount, ns: countNamespace},
			namespace.ErrFenced,
			"",
			inNs(deleteNsAccount, stale),
		),
	}
}

// rowKey names one row of RunBreakGlassDeleteNoticeStore: its name, its
// target account and the scope of the target.
type rowKey struct {
	name, target string
	ns           namespace.Name
}

// noticeRow returns one row of RunBreakGlassDeleteNoticeStore. working is the
// count that a stored delete names; a refused row has none.
func noticeRow(
	k rowKey,
	want error,
	working string,
	call func(*testing.T, *deleteNoticeFixture) error,
) deleteNoticeCase {
	return deleteNoticeCase{call: call, name: k.name, target: k.target, ns: k.ns, want: want, working: working}
}

// lastDelete deletes deleteAccount first, so that the call takes the last
// working account of the installation.
func lastDelete(call func(*testing.T, *deleteNoticeFixture) error) func(*testing.T, *deleteNoticeFixture) error {
	return func(t *testing.T, f *deleteNoticeFixture) error {
		t.Helper()

		if err := deleteWithNotice(t.Context(), f.s, deleteAccount); err != nil {
			t.Fatalf("delete the first account: %v", err)
		}

		return call(t, f)
	}
}

// lastNamespaceDelete deletes deleteNsAccount first, so that the call takes
// the last working account of the namespace.
func lastNamespaceDelete(
	call func(*testing.T, *deleteNoticeFixture) error,
) func(*testing.T, *deleteNoticeFixture) error {
	return func(t *testing.T, f *deleteNoticeFixture) error {
		t.Helper()

		if err := deleteNamespaceWithNotice(t.Context(), f.s, countNamespace, deleteNsAccount); err != nil {
			t.Fatalf("delete the first namespace account: %v", err)
		}

		return call(t, f)
	}
}

// disabledDelete disables the target first. The delete of a disabled account
// does not change the count of working accounts.
func disabledDelete(call func(*testing.T, *deleteNoticeFixture) error) func(*testing.T, *deleteNoticeFixture) error {
	return func(t *testing.T, f *deleteNoticeFixture) error {
		t.Helper()

		if err := disableWithNotice(t.Context(), f.s, deleteOther); err != nil {
			t.Fatalf("disable the account: %v", err)
		}

		return call(t, f)
	}
}

// heldDedupe stores a notice with the dedupe key of the delete first.
func heldDedupe(id string) func(*testing.T, *deleteNoticeFixture) error {
	return func(t *testing.T, f *deleteNoticeFixture) error {
		t.Helper()

		e, n := deleteNotice(t, id, audit.ServerScope)
		held := n
		held.ID = "ntf-held"

		if err := f.out.Append(t.Context(), installationFence(), []notify.Notification{held}); err != nil {
			t.Fatal(err)
		}

		return f.port.DeleteBreakGlassWithNotice(t.Context(), id, e, n)
	}
}

// deleteNotice returns the entry and the notice of a delete of id in the
// scope ns by the actor of the fixture.
func deleteNotice(t *testing.T, id string, ns namespace.Name) (audit.Entry, notify.Notification) {
	t.Helper()

	e := entry()
	e.Subject = deleteNoticeOpName
	e.At = at(59)
	e.Namespace = ns
	e.Object = principal.Ref(id)

	n, err := principal.BreakGlassDeleteNotice(id, "person", deleteNoticeActor, e.At)
	if err != nil {
		t.Fatal(err)
	}

	return e, n
}

func deleteNoticeFixtureOf(t *testing.T, s principal.Store, out notify.Outbox) deleteNoticeFixture {
	t.Helper()

	store, ok := s.(workingBreakGlassStore)
	if !ok {
		t.Fatal("missing working account store")
	}

	port, ok := s.(principal.BreakGlassNoticeStore)
	if !ok {
		t.Fatal("missing break-glass notice store")
	}

	ns := countNamespaceRecord()
	if err := store.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatal(err)
	}

	countCreateNamespace(t, store, deleteOtherNs)
	countNamespaceWorking(t, store, countNamespace, deleteNsAccount)
	countNamespaceWorking(t, store, countNamespace, deleteNsOther)
	countWorkingAccount(t, store, deleteAccount)
	countWorkingAccount(t, store, deleteOther)
	mustCreatePrincipal(t, s, newPrincipal("prn-delete-plain", "plain", principal.KindPerson))
	mustCreatePrincipal(t, s, newPrincipal(deleteNoticeActor, deleteNoticeOpName, principal.KindPerson))

	return deleteNoticeFixture{s: store, port: port, out: out, scope: notify.NewNamespaceScope(ns.ID, ns.Name)}
}

func (f *deleteNoticeFixture) rows(t *testing.T, scope notify.Scope) []notify.Notification {
	t.Helper()

	rows, err := f.out.After(t.Context(), scope, 0, 10)
	if err != nil {
		t.Fatal("read notices")
	}

	return rows
}

// entries returns the audit entries of the scope ns, oldest first.
func (f *deleteNoticeFixture) entries(t *testing.T, ns namespace.Name) []audit.Entry {
	t.Helper()

	l, ok := f.s.(auditLister)
	if !ok {
		t.Fatalf("the store %T keeps no audit log to read", f.s)
	}

	listing, err := l.List(t.Context(), ns, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit entries of %q: %v", ns, err)
	}

	return listing.Entries
}

// snapshot counts the audit entries and the notices of both scopes.
func (f *deleteNoticeFixture) snapshot(t *testing.T) [4]int {
	t.Helper()

	return [4]int{
		len(f.entries(t, audit.ServerScope)), len(f.entries(t, countNamespace)),
		len(f.rows(t, notify.ServerScope())), len(f.rows(t, f.scope)),
	}
}

func (f *deleteNoticeFixture) check(t *testing.T, tc deleteNoticeCase) {
	t.Helper()

	err := tc.call(t, f)
	if !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
		t.Fatalf("delete error = %v, want %v", err, tc.want)
	}

	if tc.want != nil {
		// The setup of a row may store its own changes first, so compare
		// with a second refused call of the same row.
		f.checkRefused(t, tc)

		return
	}

	if _, getErr := f.s.GetPrincipal(t.Context(), tc.target); !errors.Is(getErr, principal.ErrNotFound) {
		t.Fatalf("account after the delete: %v, want ErrNotFound", getErr)
	}

	f.checkNotice(t, tc, notify.ServerScope())

	logScope := audit.ServerScope
	if tc.ns != "" {
		f.checkNotice(t, tc, f.scope)
		logScope = tc.ns
	}

	f.checkEntry(t, tc, logScope)
}

// checkRefused runs the call of the row again and checks that the refusal
// changes no account, no audit log and no outbox.
func (f *deleteNoticeFixture) checkRefused(t *testing.T, tc deleteNoticeCase) {
	t.Helper()

	before := f.snapshot(t)
	got, getErr := f.s.GetPrincipal(t.Context(), tc.target)

	if err := retryCall(t, f, tc); !errors.Is(err, tc.want) {
		t.Fatalf("second delete error = %v, want %v", err, tc.want)
	}

	if f.snapshot(t) != before {
		t.Fatal("refusal changed the audit log or an outbox")
	}

	again, againErr := f.s.GetPrincipal(t.Context(), tc.target)
	if (getErr == nil) != (againErr == nil) || !again.DisabledAt.Equal(got.DisabledAt) {
		t.Fatal("refusal changed the account")
	}
}

// retryCall runs the delete of the row with no setup of its own.
func retryCall(t *testing.T, f *deleteNoticeFixture, tc deleteNoticeCase) error {
	t.Helper()

	switch tc.name {
	case "floor":
		e, n := deleteNotice(t, deleteOther, audit.ServerScope)

		return f.port.DeleteBreakGlassWithNotice(t.Context(), deleteOther, e, n)
	case "namespace floor":
		e, n := deleteNotice(t, deleteNsOther, countNamespace)

		return f.port.DeleteNamespaceBreakGlassWithNotice(t.Context(), deleteNsOther, fenceOf(countNamespace), e, n)
	case "disabled actor", "dedupe key held":
		e, n := deleteNotice(t, deleteAccount, audit.ServerScope)

		return f.port.DeleteBreakGlassWithNotice(t.Context(), deleteAccount, e, n)
	default:
		return tc.call(t, f)
	}
}

func (f *deleteNoticeFixture) checkNotice(t *testing.T, tc deleteNoticeCase, scope notify.Scope) {
	t.Helper()

	rows := f.rows(t, scope)

	var got []notify.Notification

	for i := range rows {
		if rows[i].Type == notify.BreakGlassDeleted {
			got = append(got, rows[i])
		}
	}

	if len(got) != 1 {
		t.Fatalf("delete notices in %v = %d, want one", scope.ID(), len(got))
	}

	nsID := ""
	if tc.ns != "" {
		nsID = f.scope.ID().String()
	}

	checkDeleteNoticeOf(t, &got[0], tc, nsID)
}

// checkDeleteNoticeOf checks one stored delete notice of the row tc.
func checkDeleteNoticeOf(t *testing.T, n *notify.Notification, tc deleteNoticeCase, nsID string) {
	t.Helper()

	_, want := deleteNotice(t, tc.target, audit.ServerScope)

	if n.DedupeKey != want.DedupeKey || !strings.HasPrefix(n.DedupeKey, "break-glass.deleted/") ||
		n.Attributes[principal.NoticeAttrWorkingRemaining] != tc.working ||
		n.Attributes[principal.NoticeAttrDeletedAt] == "" ||
		n.Attributes[principal.NoticeAttrNamespaceID] != nsID ||
		n.Summary != want.Summary || n.Subject != "" || n.Agent != "" {
		t.Fatalf("delete notice = %+v, want %+v with %s working", n, want, tc.working)
	}
}

func (f *deleteNoticeFixture) checkEntry(t *testing.T, tc deleteNoticeCase, ns namespace.Name) {
	t.Helper()

	var found *audit.Entry

	entries := f.entries(t, ns)
	for i := range entries {
		e := &entries[i]
		if e.Object == principal.Ref(tc.target) && e.Outcome == audit.OutcomeSuccess && len(e.Changes) != 0 {
			found = e

			break
		}
	}

	if found == nil {
		t.Fatalf("no audit entry of the delete in %q", ns)
	}

	changes := map[string]string{}
	for _, c := range found.Changes {
		changes[c.Key] = c.New
	}

	if changes[principal.ChangeNoticeType] != string(notify.BreakGlassDeleted) ||
		!strings.HasPrefix(changes[principal.ChangeNoticeDedupeKey], "break-glass.deleted/") ||
		changes[principal.NoticeAttrWorkingRemaining] != tc.working ||
		(tc.ns != "") != (changes[principal.NoticeAttrNamespaceID] != "") {
		t.Fatalf("changes of the delete entry = %v", changes)
	}
}

// testPlainDeleteRefusesBreakGlass proves that the plain deletes of the store
// refuse a break-glass account with ErrBreakGlassNeedsNotice and store
// nothing.
func testPlainDeleteRefusesBreakGlass(t *testing.T, f *deleteNoticeFixture) {
	t.Helper()

	ctx := t.Context()
	before := f.snapshot(t)

	e := entry()
	e.Object = principal.Ref(deleteAccount)
	wantErr(t, "plain DeletePrincipal", f.s.DeletePrincipal(ctx, deleteAccount, e), principal.ErrBreakGlassNeedsNotice)

	ne := nsEntry(countNamespace)
	ne.Object = principal.Ref(deleteNsAccount)
	wantErr(
		t,
		"plain DeleteNamespacePrincipal",
		f.s.DeleteNamespacePrincipal(
			ctx,
			deleteNsAccount,
			fenceOf(countNamespace),
			ne,
		),
		principal.ErrBreakGlassNeedsNotice,
	)

	wantEnabled(t, f.s, deleteAccount)
	wantEnabled(t, f.s, deleteNsAccount)

	if f.snapshot(t) != before {
		t.Fatal("a refused plain delete changed the audit log or an outbox")
	}
}

// RunBreakGlassDeleteNoticeRollback checks a real insert failure of the
// delete after the floor checks pass: the account stays, and no audit entry
// and no notice exists.
func RunBreakGlassDeleteNoticeRollback(
	t *testing.T, s principal.Store, out notify.Outbox, inject func(), table string,
) {
	t.Helper()

	f := deleteNoticeFixtureOf(t, s, out)
	before := f.snapshot(t)

	inject()

	e, n := deleteNotice(t, deleteAccount, audit.ServerScope)

	err := f.port.DeleteBreakGlassWithNotice(t.Context(), deleteAccount, e, n)
	if err == nil || !strings.Contains(err.Error(), "injected disable failure") {
		t.Fatalf("the delete did not reach the failing insert: %v", err)
	}

	if errors.Is(err, principal.ErrBreakGlassNoticeFailed) != (table == "notifications") {
		t.Fatal("incorrect delete failure category")
	}

	wantEnabled(t, f.s, deleteAccount)

	if f.snapshot(t) != before {
		t.Fatal("the failed transaction left an audit entry or a notice")
	}
}
