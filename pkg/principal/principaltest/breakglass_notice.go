package principaltest

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

// RunBreakGlassNoticeStore checks the transaction through both public ports.
func RunBreakGlassNoticeStore(t *testing.T, open func(t *testing.T) (principal.Store, notify.Outbox)) {
	t.Helper()
	for _, tc := range []struct {
		name   string
		change func(n *notify.Notification)
		want   error
	}{
		{"commit", nil, nil},
		{"namespace collision", nil, principal.ErrBreakGlassNoticeFailed},
		{"server collision", nil, principal.ErrBreakGlassNoticeFailed},
		{"wrong scope", func(n *notify.Notification) { n.Scope = notify.NewNamespaceScope(namespace.NewID(), "another") }, notify.ErrInvalid},
		{"claimed namespace", func(n *notify.Notification) {
			n.Attributes[principal.NoticeAttrNamespaceID] = namespace.NewID().String()
		}, notify.ErrInvalid},
		{"invalid severity", func(n *notify.Notification) { n.Severity = 0 }, notify.ErrInvalid},
		{"wrong target", func(n *notify.Notification) { n.Attributes["principal.id"] = "prn-other" }, notify.ErrInvalid},
		{"wrong recipient", func(n *notify.Notification) {
			n.Recipients[0] = notify.Recipient{Principal: "prn-other", Admins: false, Group: ""}
		}, notify.ErrInvalid},
		{"free text", func(n *notify.Notification) { n.Subject = "private" }, notify.ErrInvalid},
		{"stale actor", nil, principal.ErrBreakGlassActorRefused},
		{"disabled actor", nil, principal.ErrBreakGlassActorRefused},
		{"bootstrap commit", nil, nil},
		{"unknown actor", nil, principal.ErrBreakGlassActorRefused},
		{"lookalike bootstrap", nil, principal.ErrBreakGlassActorRefused},
		{"bootstrap with token", nil, principal.ErrBreakGlassActorRefused},
		{"bootstrap with IdP subject", nil, principal.ErrBreakGlassActorRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, out := open(t)
			f := noticeFixtureOf(t, s, out)
			if tc.change != nil {
				tc.change(&f.n)
			}
			f.prepare(t, tc.name)
			f.check(t, tc.want)
		})
	}
	t.Run("disabled target", func(t *testing.T) {
		t.Parallel()
		s, out := open(t)
		f := noticeFixtureOf(t, s, out)
		f.checkDisabledTarget(t)
	})
	t.Run("not break-glass", func(t *testing.T) {
		t.Parallel()
		s, out := open(t)
		f := noticeFixtureOf(t, s, out)
		f.checkPlainTarget(t, s)
	})
}

type noticeFixture struct {
	s     workingBreakGlassStore
	port  principal.BreakGlassNoticeStore
	out   notify.Outbox
	scope notify.Scope
	e     audit.Entry
	n     notify.Notification
}

const noticeAccount = "prn-notice-a"

func noticeFixtureOf(t *testing.T, s principal.Store, out notify.Outbox) noticeFixture {
	t.Helper()
	store, ok := s.(workingBreakGlassStore)
	if !ok {
		t.Fatal("missing working account store")
	}
	port, ok := s.(principal.BreakGlassNoticeStore)
	if !ok {
		t.Fatal("missing disable notice store")
	}
	ns := countNamespaceRecord()
	if err := store.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatal(err)
	}
	countNamespaceWorking(t, store, countNamespace, noticeAccount)
	countNamespaceWorking(t, store, countNamespace, "prn-notice-b")
	countNamespaceBreakGlass(t, store, countNamespace, "prn-no-key")
	countWorkingAccount(t, store, "prn-other-scope")
	mustCreatePrincipal(t, s, newPrincipal("prn-actor", "operator", principal.KindPerson))
	e := entry()
	e.Subject = "operator"
	e.At = at(59)
	e.Object = principal.Ref(noticeAccount)
	n, err := principal.BreakGlassDisableNotice(noticeAccount, "person", "prn-actor", e.At)
	if err != nil {
		t.Fatal(err)
	}
	return noticeFixture{s: store, port: port, out: out, scope: notify.NewNamespaceScope(ns.ID, ns.Name), e: e, n: n}
}

func (f *noticeFixture) prepare(t *testing.T, name string) {
	t.Helper()
	switch name {
	case "disabled actor":
		e := entry()
		e.Object = principal.Ref("prn-actor")
		if err := f.s.DisablePrincipal(t.Context(), "prn-actor", e); err != nil {
			t.Fatal(err)
		}
	case "stale actor":
		n, err := principal.BreakGlassDisableNotice(noticeAccount, "person", "prn-replaced", f.e.At)
		if err != nil {
			t.Fatal(err)
		}
		f.n = n
	case "namespace collision", "server collision":
		n := f.n
		n.ID = "ntf-existing"
		fence := installationFence()
		if name == "namespace collision" {
			n.Scope = f.scope
			fence = fenceOf(countNamespace)
		}
		if err := f.out.Append(t.Context(), fence, []notify.Notification{n}); err != nil {
			t.Fatal(err)
		}

	default:
		f.prepareActor(t, name)
	}
}

// prepareActor sets the caller of the rows that test the actor checks of the
// write transaction.
func (f *noticeFixture) prepareActor(t *testing.T, name string) {
	t.Helper()
	switch name {
	case "unknown actor":
		// A person notice for a subject with no stored record. Only the
		// bootstrap token may have no record.
		f.e.Subject = "nobody"
	case "bootstrap commit":
		f.bootstrap(t)
	case "lookalike bootstrap":
		f.bootstrap(t)
		f.e.Subject = "administrator"
	case "bootstrap with token":
		f.bootstrap(t)
		f.e.TokenID = "tok-a"
	case "bootstrap with IdP subject":
		f.bootstrap(t)
		f.e.IDPSubject = "idp-a"
	default:
		return
	}
}

func (f *noticeFixture) rows(t *testing.T, scope notify.Scope) []notify.Notification {
	t.Helper()
	rows, err := f.out.After(t.Context(), scope, 0, 3)
	if err != nil {
		t.Fatal("read notices")
	}
	return rows
}

func (f *noticeFixture) check(t *testing.T, want error) {
	t.Helper()
	server := notify.ServerScope()
	a, b := f.rows(t, server), f.rows(t, f.scope)
	before := len(auditEntries(t, f.s))
	err := f.port.DisableBreakGlassWithNotice(t.Context(), noticeAccount, f.e, f.n)
	if !errors.Is(err, want) {
		t.Fatalf("disable error = %T, want %v", err, want)
	}
	if want != nil {
		wantEnabled(t, f.s, noticeAccount)
		if len(auditEntries(t, f.s)) != before || len(f.rows(t, server)) != len(a) ||
			len(f.rows(t, f.scope)) != len(b) {
			t.Fatal("refusal changed the audit log or an outbox")
		}
		return
	}
	p, err := f.s.GetPrincipal(t.Context(), noticeAccount)
	if err != nil || !p.DisabledAt.Equal(f.e.At) || len(auditEntries(t, f.s)) != before+1 {
		t.Fatal("missing disable or audit")
	}
	x, y := f.checkScope(t, server), f.checkScope(t, f.scope)
	if x == y {
		t.Fatal("the scope copies share a notification ID")
	}
	f.checkAuditChanges(t)
}

// checkAuditChanges reads the stored entry of the disable. It names the
// notice and the facts that the transaction read.
func (f *noticeFixture) checkAuditChanges(t *testing.T) {
	t.Helper()
	entries := auditEntries(t, f.s)
	last := entries[len(entries)-1]
	want := map[string]string{
		principal.ChangeNoticeType:           string(notify.BreakGlassDisabled),
		principal.ChangeNoticeDedupeKey:      f.n.DedupeKey,
		principal.NoticeAttrWorkingRemaining: "1",
		principal.NoticeAttrNamespaceID:      f.scope.ID().String(),
	}
	for key, value := range want {
		if !slices.ContainsFunc(last.Changes, func(c audit.Change) bool { return c.Key == key && c.New == value }) {
			t.Errorf("the audit entry of the disable has no change %s = %s", key, value)
		}
	}
}

// bootstrap makes the caller the bootstrap admin token, which has no stored
// record.
func (f *noticeFixture) bootstrap(t *testing.T) {
	t.Helper()
	const actor = principal.NoticeActorBootstrap
	n, err := principal.BreakGlassDisableNotice(noticeAccount, actor, actor, f.e.At)
	if err != nil {
		t.Fatal(err)
	}
	f.e.Subject = "admin"
	f.n = n
}

// checkDisabledTarget disables the account, then sends a second valid
// disable. The store refuses it with ErrDisabled and writes no second
// notice and no second audit entry.
func (f *noticeFixture) checkDisabledTarget(t *testing.T) {
	t.Helper()
	if err := f.port.DisableBreakGlassWithNotice(t.Context(), noticeAccount, f.e, f.n); err != nil {
		t.Fatal(err)
	}
	server := notify.ServerScope()
	before, a, b := len(auditEntries(t, f.s)), len(f.rows(t, server)), len(f.rows(t, f.scope))
	e := f.e
	e.At = e.At.Add(time.Second)
	n, err := principal.BreakGlassDisableNotice(noticeAccount, "person", "prn-actor", e.At)
	if err != nil {
		t.Fatal(err)
	}
	err = f.port.DisableBreakGlassWithNotice(t.Context(), noticeAccount, e, n)
	if !errors.Is(err, principal.ErrDisabled) {
		t.Fatalf("second disable error = %v, want ErrDisabled", err)
	}
	if len(auditEntries(t, f.s)) != before || len(f.rows(t, server)) != a || len(f.rows(t, f.scope)) != b {
		t.Fatal("the refused disable changed the audit log or an outbox")
	}
}

func (f *noticeFixture) checkScope(t *testing.T, scope notify.Scope) string {
	t.Helper()
	rows := f.rows(t, scope)
	if len(rows) != 1 {
		t.Fatalf("notice count = %d, want one", len(rows))
	}
	n := rows[0]
	if n.Scope != scope || n.Type != notify.BreakGlassDisabled || n.DedupeKey != f.n.DedupeKey ||
		n.Attributes["working.remaining"] != "1" || n.Attributes["namespace.id"] != f.scope.ID().String() ||
		!slices.Equal(n.Recipients, f.n.Recipients) || n.Subject != "" || n.Agent != "" || n.Summary != f.n.Summary {
		t.Fatal("incorrect scope, count or payload")
	}
	return n.ID
}

// RunBreakGlassNoticeRollback checks a real insert failure after the floor checks pass.
func RunBreakGlassNoticeRollback(t *testing.T, s principal.Store, out notify.Outbox, inject func(), table string) {
	t.Helper()
	f := noticeFixtureOf(t, s, out)
	before := len(auditEntries(t, f.s))
	inject()
	err := f.port.DisableBreakGlassWithNotice(t.Context(), noticeAccount, f.e, f.n)
	if err == nil || !strings.Contains(err.Error(), "injected disable failure") {
		t.Fatal("the disable did not reach the failing insert")
	}
	if errors.Is(err, principal.ErrBreakGlassNoticeFailed) != (table == "notifications") {
		t.Fatal("incorrect disable failure category")
	}
	wantEnabled(t, f.s, noticeAccount)
	if len(auditEntries(t, f.s)) != before || len(f.rows(t, notify.ServerScope())) != 0 ||
		len(f.rows(t, f.scope)) != 0 {
		t.Fatal("the failed transaction left an audit entry or notice")
	}
}

// checkPlainTarget sends a valid notice for an account without the
// break-glass flag. The transaction must refuse it and change nothing.
func (f *noticeFixture) checkPlainTarget(t *testing.T, s principal.Store) {
	t.Helper()
	const plain = "prn-notice-plain"
	mustCreatePrincipal(t, s, newPrincipal(plain, "plain", principal.KindPerson))
	e := f.e
	e.Object = principal.Ref(plain)
	n, err := principal.BreakGlassDisableNotice(plain, "person", "prn-actor", e.At)
	if err != nil {
		t.Fatal(err)
	}
	server := notify.ServerScope()
	before, rows := len(auditEntries(t, f.s)), len(f.rows(t, server))
	err = f.port.DisableBreakGlassWithNotice(t.Context(), plain, e, n)
	if !errors.Is(err, principal.ErrNotBreakGlass) {
		t.Fatalf("disable error = %v, want ErrNotBreakGlass", err)
	}
	wantEnabled(t, f.s, plain)
	if len(auditEntries(t, f.s)) != before || len(f.rows(t, server)) != rows {
		t.Fatal("refusal changed the audit log or the outbox")
	}
}

// RunDisableNamespace checks the persisted owner after another namespace takes
// its name. The replacement has no working account.
func RunDisableNamespace(
	t *testing.T,
	s principal.Store,
	out notify.Outbox,
	rename func(*testing.T, string, string),
	hide func(),
) {
	t.Helper()
	const current = "renamed-team"
	f := noticeFixtureOf(t, s, out)
	countWorkingAccount(t, f.s, "prn-second-server-account")
	rename(t, countNamespace.String(), current)
	// Grants name their namespace. Give the peer a grant on the new name.
	countGrant(t, f.s, namespaceGrantOn("grt-current", current,
		access.Subject{Kind: access.SubjectPrincipal, ID: "prn-notice-b"}, access.RoleAdmin))
	replacement := countNamespaceRecord()
	if err := f.s.CreateNamespace(t.Context(), replacement); err != nil {
		t.Fatal("reuse the former name")
	}
	f.scope = notify.NewNamespaceScope(f.scope.ID(), current)
	other := notify.NewNamespaceScope(replacement.ID, replacement.Name)
	if hide != nil {
		hide()
		f.checkMissingNamespace(t)
		return
	}
	f.check(t, nil)
	entries := auditEntries(t, f.s)
	e := entries[len(entries)-1]
	if e.Namespace != audit.ServerScope || e.Object != f.e.Object || e.Outcome != audit.OutcomeSuccess ||
		!slices.ContainsFunc(e.Changes, func(c audit.Change) bool {
			return c.Key == principal.NoticeAttrNamespaceID && c.New == f.scope.ID().String()
		}) {
		t.Fatal("the disable audit entry must name the original namespace ID")
	}
	if len(f.rows(t, other)) != 0 {
		t.Fatal("the replacement namespace received a notice")
	}
}

func (f *noticeFixture) checkMissingNamespace(t *testing.T) {
	t.Helper()
	before := len(auditEntries(t, f.s))
	err := f.port.DisableBreakGlassWithNotice(t.Context(), noticeAccount, f.e, f.n)
	if !errors.Is(err, principal.ErrBreakGlassNoticeFailed) || !errors.Is(err, namespace.ErrNotFound) ||
		errors.Is(err, notify.ErrInvalid) {
		t.Fatal("want a missing namespace before the outbox append")
	}
	wantEnabled(t, f.s, noticeAccount)
	scopes, readErr := f.out.Scopes(t.Context(), "disable-test")
	if readErr != nil || len(scopes) != 0 || len(auditEntries(t, f.s)) != before {
		t.Fatal("the failed disable changed the audit log or an outbox")
	}
}
