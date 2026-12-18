package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

// revBreakGlass stores an enabled break-glass person with the ID id.
func revBreakGlass(t *testing.T, s RevocationStore, id string) {
	t.Helper()

	p := principal.Principal{
		CreatedAt: revAt(0), UpdatedAt: revAt(0), DisabledAt: time.Time{},
		ID: id, Subject: "subject-" + id, DisplayName: "Name of " + id, Kind: principal.KindPerson,
		Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: true,
	}

	if err := s.CreatePrincipal(t.Context(), p, revEntry(principal.Ref(id), revAt(0))); err != nil {
		t.Fatalf("create break-glass principal %q: %v", id, err)
	}
}

// testBreakGlassInMaintenance proves that the disable of one of two
// break-glass accounts works in maintenance mode, that the disable of the last
// one is refused there and appends no entry, and that the enable of a disabled
// one is refused there: an enable is not on the control path.
func testBreakGlassInMaintenance(t *testing.T, s RevocationStore) {
	t.Helper()

	ctx := t.Context()

	revBreakGlass(t, s, "prn-bg1")
	revBreakGlass(t, s, "prn-bg2")
	revEnter(t, s)

	if err := s.DisablePrincipal(ctx, "prn-bg1", revEntry(principal.Ref("prn-bg1"), revAt(10))); err != nil {
		t.Fatalf("disable of one of two break-glass accounts in maintenance mode: %v", err)
	}

	before := revAuditTotal(t, s)

	err := s.DisablePrincipal(ctx, "prn-bg2", revEntry(principal.Ref("prn-bg2"), revAt(11)))
	if !errors.Is(err, principal.ErrNoWorkingBreakGlass) {
		t.Fatalf(
			"disable of the last break-glass account in maintenance mode: err = %v, want ErrNoWorkingBreakGlass",
			err,
		)
	}

	if got := revAuditTotal(t, s); got != before {
		t.Fatalf("audit entries after the refused disable = %d, want %d", got, before)
	}

	err = s.EnablePrincipal(ctx, "prn-bg1", revEntry(principal.Ref("prn-bg1"), revAt(12)))
	if !errors.Is(err, maintenance.ErrInMaintenance) {
		t.Fatalf("enable of a break-glass account in maintenance mode: err = %v, want ErrInMaintenance", err)
	}

	got, err := s.GetPrincipal(ctx, "prn-bg2")
	if err != nil || !got.DisabledAt.IsZero() {
		t.Fatalf("last break-glass account after the refused disable = %+v, %v; want present and enabled", got, err)
	}
}

// testRestoreKeepsOneBreakGlass proves that the replay of a disable never
// leaves the installation with no enabled break-glass account. The backup
// holds the accounts A and B. Later the live data gets C, and in maintenance
// mode A and B are disabled, which the store allows while C is enabled. The
// restore replaces the data with the backup, which holds no C, and replays
// both disables. The replay skips the second one: B stays enabled, and the
// audit log holds one entry with the outcome denied and the reason
// principal.no-working-break-glass.
func testRestoreKeepsOneBreakGlass(t *testing.T, s RevocationStore) {
	t.Helper()

	ctx := t.Context()

	revBreakGlass(t, s, "prn-bg-a")
	revBreakGlass(t, s, "prn-bg-b")

	export := revTakeExport(t, s)

	revBreakGlass(t, s, "prn-bg-c")
	revEnter(t, s)

	for i, id := range []string{"prn-bg-a", "prn-bg-b"} {
		err := s.DisablePrincipal(ctx, id, revEntry(principal.Ref(id), revAt(10+i)))
		if err != nil {
			t.Fatalf("disable of %s in maintenance mode: %v", id, err)
		}
	}

	revStageAndApply(t, s, export)

	if countEnabledBreakGlass(t, s, "prn-bg-a", "prn-bg-b") != 1 {
		t.Fatal("enabled break-glass accounts after the restore, want exactly one")
	}

	entries := revReplayEntries(t, s)
	if len(entries) != 2 {
		t.Fatalf(
			"replay audit entries = %d, want 2: the disable that applied and the one that was skipped",
			len(entries),
		)
	}

	applied, kept := entries[0], entries[1]
	if applied.Outcome != audit.OutcomeSuccess || applied.Reason != "" {
		t.Fatalf("entry of the disable that applied = %+v, want success with no reason", applied)
	}

	if kept.Outcome != audit.OutcomeDenied || kept.Reason != maintenance.ReasonNoWorkingBreakGlass ||
		kept.Object != principal.Ref("prn-bg-b") {
		t.Fatalf("entry of the skipped disable = outcome %q, reason %q, object %q; want denied, %q, %q",
			kept.Outcome, kept.Reason, kept.Object, maintenance.ReasonNoWorkingBreakGlass, principal.Ref("prn-bg-b"))
	}
}

// revBreakGlassTempAdmin makes the break-glass account id a temporary
// administrator.
func revBreakGlassTempAdmin(t *testing.T, s RevocationStore, id string) {
	t.Helper()

	record := tempadmin.TempAdmin{
		CreatedAt:      revAt(2),
		ExpiresAt:      revAt(2).Add(tempadmin.Lifetime),
		EndedAt:        time.Time{},
		ReviewOpenedAt: time.Time{},
		PrincipalID:    id,
		Subject:        "subject-" + id,
		CreatedBy:      "admin",
		Reason:         "every administrator lost access",
	}

	if err := s.CreateTempAdmin(t.Context(), record, revEntry(tempadmin.Ref(id), revAt(2))); err != nil {
		t.Fatalf("create temporary administrator %q: %v", id, err)
	}
}

// testRestoreKeepsOneBreakGlassAtTempAdminExpiry proves that the replay of the
// expiry of a temporary administrator never leaves the installation with no
// enabled break-glass account. The backup holds the break-glass accounts A and
// B, both temporary administrators. Later the live data gets C, and in
// maintenance mode the expiry of A and of B runs, which the store allows while
// C is enabled. The restore replaces the data with the backup, which holds no
// C, and replays both expiries. The replay ends both records, but it keeps B
// enabled, and the audit log holds one entry with the outcome denied and the
// reason principal.no-working-break-glass. The test fails when the replay of
// the expiry has no such condition.
func testRestoreKeepsOneBreakGlassAtTempAdminExpiry(t *testing.T, s RevocationStore) {
	t.Helper()

	ctx := t.Context()

	for _, id := range []string{"prn-bg-a", "prn-bg-b"} {
		revBreakGlass(t, s, id)
		revBreakGlassTempAdmin(t, s, id)
	}

	export := revTakeExport(t, s)

	revBreakGlass(t, s, "prn-bg-c")
	revEnter(t, s)

	for i, id := range []string{"prn-bg-a", "prn-bg-b"} {
		if err := s.ExpireTempAdmin(ctx, id, revEntry(tempadmin.Ref(id), revAt(10+i))); err != nil {
			t.Fatalf("expiry of %s in maintenance mode: %v", id, err)
		}
	}

	revStageAndApply(t, s, export)

	if got := countEnabledBreakGlass(t, s, "prn-bg-a", "prn-bg-b"); got != 1 {
		t.Fatalf("enabled break-glass accounts after the restore = %d, want exactly one", got)
	}

	entries := revReplayEntries(t, s)
	if len(entries) != 2 {
		t.Fatalf("replay audit entries = %d, want 2: the expiry that applied and the one that kept the account",
			len(entries))
	}

	applied, kept := entries[0], entries[1]
	if applied.Outcome != audit.OutcomeSuccess || applied.Reason != "" {
		t.Fatalf("entry of the expiry that applied = %+v, want success with no reason", applied)
	}

	if kept.Outcome != audit.OutcomeDenied || kept.Reason != maintenance.ReasonNoWorkingBreakGlass ||
		kept.Object != tempadmin.Ref("prn-bg-b") {
		t.Fatalf("entry of the expiry that kept the account = outcome %q, reason %q, object %q; want denied, %q, %q",
			kept.Outcome, kept.Reason, kept.Object, maintenance.ReasonNoWorkingBreakGlass, tempadmin.Ref("prn-bg-b"))
	}
}

// countEnabledBreakGlass returns how many of the principals ids exist and are
// enabled.
func countEnabledBreakGlass(t *testing.T, s RevocationStore, ids ...string) int {
	t.Helper()

	n := 0

	for _, id := range ids {
		got, err := s.GetPrincipal(t.Context(), id)

		switch {
		case errors.Is(err, principal.ErrNotFound):
		case err != nil:
			t.Fatalf("get principal %q: %v", id, err)
		case got.DisabledAt.IsZero():
			n++
		default:
		}
	}

	return n
}

// revBreakGlassIn stores an enabled break-glass person with the ID id in the
// scope ns: the installation when ns is empty, else the namespace ns, which
// must exist.
func revBreakGlassIn(t *testing.T, s RevocationStore, id string, ns namespace.Name) {
	t.Helper()

	if ns == "" {
		revBreakGlass(t, s, id)

		return
	}

	p := principal.Principal{
		CreatedAt: revAt(0), UpdatedAt: revAt(0), DisabledAt: time.Time{},
		ID: id, Subject: "subject-" + id, DisplayName: "Name of " + id, Kind: principal.KindPerson,
		Source: principal.SourceLocal, Namespace: ns, GroupCount: 0, BreakGlass: true,
	}

	fence := namespace.Fence{Namespace: ns, FailoverVersion: 1}
	entry := revEntryIn(ns, principal.Ref(id), revAt(0))

	if err := s.CreateNamespacePrincipal(t.Context(), p, fence, entry); err != nil {
		t.Fatalf("create break-glass principal %q of %q: %v", id, ns, err)
	}
}

// revNamespaceNamed creates the namespace name.
func revNamespaceNamed(t *testing.T, s RevocationStore, name namespace.Name) {
	t.Helper()

	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: revAt(0), Name: name, PrimaryInstallation: "eu-west",
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}

	if err := s.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace %q: %v", name, err)
	}
}

// breakGlassScopeCase is one row of the scope cases of the replay: the scope
// of the disabled accounts and the scope of an enabled break-glass account
// that the replay must not count.
type breakGlassScopeCase struct {
	name      string
	target    namespace.Name
	bystander namespace.Name
}

// breakGlassScopeCases returns the scope cases of the replay of a disable.
func breakGlassScopeCases() []breakGlassScopeCase {
	return []breakGlassScopeCase{
		{name: "a namespace account with an installation account", target: "team", bystander: ""},
		{name: "a namespace account with an account of another namespace", target: "team", bystander: "other"},
		{name: "an installation account with a namespace account", target: "", bystander: "team"},
	}
}

// testRestoreKeepsOneBreakGlassInScope proves that the replay of a disable
// counts the floor in the scope of the disabled account only: an enabled
// break-glass account of another scope does not let the replay disable the
// last one of the scope. The backup holds the accounts A and B of the target
// scope and an enabled account of another scope. Later the live data gets C
// in the target scope, and in maintenance mode A and B are disabled, which the
// store allows while C is enabled. The restore replaces the data with the
// backup, which holds no C, and replays both disables. The test fails when the
// replay counts an account of another scope: B must stay enabled, and the
// audit log must hold a denied entry for it.
func testRestoreKeepsOneBreakGlassInScope(t *testing.T, s RevocationStore, tc breakGlassScopeCase) {
	t.Helper()

	revNamespaceNamed(t, s, "team")
	revNamespaceNamed(t, s, "other")

	const a, b, c, bystander = "prn-scope-a", "prn-scope-b", "prn-scope-c", "prn-scope-bystander"

	revBreakGlassIn(t, s, a, tc.target)
	revBreakGlassIn(t, s, b, tc.target)
	revBreakGlassIn(t, s, bystander, tc.bystander)

	export := revTakeExport(t, s)

	revBreakGlassIn(t, s, c, tc.target)
	revEnter(t, s)

	for i, id := range []string{a, b} {
		err := s.DisablePrincipal(t.Context(), id, revEntry(principal.Ref(id), revAt(10+i)))
		if err != nil {
			t.Fatalf("disable of %s in maintenance mode: %v", id, err)
		}
	}

	revStageAndApply(t, s, export)

	if n := countEnabledBreakGlass(t, s, a, b); n != 1 {
		t.Fatalf("enabled break-glass accounts of the target scope after the restore = %d, want 1", n)
	}

	if countEnabledBreakGlass(t, s, bystander) != 1 {
		t.Fatal("the break-glass account of the other scope is not enabled after the restore")
	}

	entries := revReplayEntries(t, s)
	if len(entries) != 2 {
		t.Fatalf("replay audit entries = %d, want 2: the disable that applied and the one that was skipped",
			len(entries))
	}

	kept := entries[1]
	if kept.Outcome != audit.OutcomeDenied || kept.Reason != maintenance.ReasonNoWorkingBreakGlass ||
		kept.Object != principal.Ref(b) {
		t.Fatalf("entry of the skipped disable = outcome %q, reason %q, object %q; want denied, %q, %q",
			kept.Outcome, kept.Reason, kept.Object, maintenance.ReasonNoWorkingBreakGlass, principal.Ref(b))
	}
}

// testRestoreKeepsAccessOfKeptBreakGlassAtTempAdminExpiry proves that the
// replay of the expiry of a temporary administrator takes nothing from the
// break-glass account that it keeps enabled. The backup holds the break-glass
// accounts A and B, both temporary administrators, and each holds a grant on
// the installation and a token. In maintenance mode the expiry of A and of B
// runs, and the restore replays both. The replay ends both records, disables
// A and takes away its grant and token. It keeps B enabled, and B keeps its
// grant and its token, so that the installation keeps one account that can
// sign in. The test fails when a step after the disable has no such condition.
func testRestoreKeepsAccessOfKeptBreakGlassAtTempAdminExpiry(t *testing.T, s RevocationStore) {
	t.Helper()

	ctx := t.Context()

	for i, id := range []string{"prn-bg-a", "prn-bg-b"} {
		revBreakGlass(t, s, id)
		revBreakGlassTempAdmin(t, s, id)
		revMustGrantFor(t, s, revGrantSpec{id: "grt-" + id, holder: id, obj: identity.ServerObject()}, revNoFence())
		revMustToken(t, s, revToken("tok-"+id, id, accesstoken.KindPersonal), 100+i)
	}

	revMustGroupWithMembers(t, s, "grp-bg", "prn-bg-a", "prn-bg-b")

	export := revTakeExport(t, s)

	revEnter(t, s)

	for i, id := range []string{"prn-bg-a", "prn-bg-b"} {
		if err := s.ExpireTempAdmin(ctx, id, revEntry(tempadmin.Ref(id), revAt(10+i))); err != nil {
			t.Fatalf("expiry of %s in maintenance mode: %v", id, err)
		}
	}

	revStageAndApply(t, s, export)

	if got := countEnabledBreakGlass(t, s, "prn-bg-a", "prn-bg-b"); got < 1 {
		t.Fatalf("enabled break-glass accounts after the restore = %d, want at least one", got)
	}

	revGrantRevoked(t, s, "grt-prn-bg-a")
	revTokenRevoked(t, s, "tok-prn-bg-a")
	revGrantLive(t, s, "grt-prn-bg-b")
	revTokenActive(t, s, "tok-prn-bg-b")

	revWantActiveGroups(t, s, "prn-bg-a", nil)
	revWantActiveGroups(t, s, "prn-bg-b", []string{"Bg"})
}

// revMustGroupWithMembers creates a local group with the ID id and the name
// "Bg", and puts each of the principals in it.
func revMustGroupWithMembers(t *testing.T, s RevocationStore, id string, principals ...string) {
	t.Helper()

	allowCheck := principal.MemberCheck(func(_ context.Context, _ principal.GroupReads) error { return nil })

	ctx := t.Context()
	at := revAt(0)

	g := principal.Group{
		CreatedAt: at, UpdatedAt: at, ID: id, Name: "Bg", Description: "", Source: principal.SourceLocal,
		MemberCount: 0, ClosedToIdentityProvider: false,
	}

	if err := s.CreateGroup(ctx, g, revEntry("group:"+id, at)); err != nil {
		t.Fatalf("create group %q: %v", id, err)
	}

	for _, p := range principals {
		m := principal.Membership{
			AddedAt: at, SuspendedAt: time.Time{}, GroupID: id, PrincipalID: p,
			Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive,
			Pinned: false,
		}

		if err := s.AddMember(ctx, m, revEntry("group:"+id+"#member:"+p, at), allowCheck, nil); err != nil {
			t.Fatalf("add %q to group %q: %v", p, id, err)
		}
	}
}

// revWantActiveGroups fails the test when the names of the groups in which
// the principal has an active membership differ from want.
func revWantActiveGroups(t *testing.T, s RevocationStore, id string, want []string) {
	t.Helper()

	got, err := s.ListActiveGroupNamesOf(t.Context(), id)
	if err != nil {
		t.Fatalf("active groups of %q: %v", id, err)
	}

	if len(got) != len(want) || (len(want) == 1 && got[0] != want[0]) {
		t.Fatalf("active groups of %q = %v, want %v", id, got, want)
	}
}

// testRestoreKeepsBreakGlassOfScopeAtTempAdminExpiry proves that the replay of
// the expiry of a temporary administrator counts the floor in the scope of the
// account only: an enabled break-glass account of another scope does not let
// the replay disable the last one of the scope. The backup holds the account A
// of the target scope, a temporary administrator, and an enabled account of
// another scope. The live data gets C in the target scope, and in maintenance
// mode the expiry of A runs. The restore replaces the data with the backup,
// which holds no C, and replays the expiry. A must stay enabled, with its
// grant, and the audit log must hold a denied entry for it. The test fails
// when the replay counts an account of another scope.
func testRestoreKeepsBreakGlassOfScopeAtTempAdminExpiry(t *testing.T, s RevocationStore, tc breakGlassScopeCase) {
	t.Helper()

	revNamespaceNamed(t, s, "team")
	revNamespaceNamed(t, s, "other")

	const a, c, bystander = "prn-scope-a", "prn-scope-c", "prn-scope-bystander"

	revBreakGlassIn(t, s, a, tc.target)
	revBreakGlassIn(t, s, bystander, tc.bystander)
	revBreakGlassTempAdmin(t, s, a)

	obj, fence := identity.ServerObject(), revNoFence()
	if tc.target != "" {
		obj, fence = identity.NamespaceObject(tc.target), namespace.Fence{Namespace: tc.target, FailoverVersion: 1}
	}

	revMustGrantFor(t, s, revGrantSpec{id: "grt-" + a, holder: a, obj: obj}, fence)

	export := revTakeExport(t, s)

	revBreakGlassIn(t, s, c, tc.target)
	revEnter(t, s)

	if err := s.ExpireTempAdmin(t.Context(), a, revEntry(tempadmin.Ref(a), revAt(10))); err != nil {
		t.Fatalf("expiry of %s in maintenance mode: %v", a, err)
	}

	revStageAndApply(t, s, export)

	if countEnabledBreakGlass(t, s, a) != 1 {
		t.Fatal("the break-glass account of the target scope is not enabled after the restore")
	}

	revGrantLive(t, s, "grt-"+a)

	entries := revReplayEntries(t, s)
	if len(entries) != 1 {
		t.Fatalf("replay audit entries = %d, want 1: the expiry that kept the account", len(entries))
	}

	kept := entries[0]
	if kept.Outcome != audit.OutcomeDenied || kept.Reason != maintenance.ReasonNoWorkingBreakGlass ||
		kept.Object != tempadmin.Ref(a) {
		t.Fatalf("entry of the expiry that kept the account = outcome %q, reason %q, object %q; want denied, %q, %q",
			kept.Outcome, kept.Reason, kept.Object, maintenance.ReasonNoWorkingBreakGlass, tempadmin.Ref(a))
	}
}

// testBreakGlassSweepNotice exercises the scheduled expiry and its retry.
// The second account keeps the expiry above the last enabled account.
func testBreakGlassSweepNotice(t *testing.T, s RevocationStore) {
	t.Helper()
	out, ok := s.(interface {
		DisableNotices(*testing.T) []notify.Notification
	})
	if !ok {
		t.Fatal("the fixture must expose the disable notices")
	}
	const target = "prn-expire-a"
	revBreakGlass(t, s, target)
	revBreakGlass(t, s, "prn-expire-b")
	revBreakGlassTempAdmin(t, s, target)
	now := revAt(2).Add(tempadmin.Lifetime + time.Minute)
	svc, err := tempadmin.NewService(tempadmin.Config{Store: s, Reviews: nil, Now: func() time.Time { return now }, Logger: nil})
	if err != nil {
		t.Fatal("create the expiry service")
	}
	before := revAuditTotal(t, s)
	var e audit.Entry
	e.Channel = audit.ChannelAPI
	done, err := svc.Sweep(t.Context(), e)
	if err != nil || len(done) != 1 || done[0] != target {
		t.Fatal("want one expired account")
	}
	account, err := s.GetPrincipal(t.Context(), target)
	if err != nil || !account.DisabledAt.Equal(now) {
		t.Fatal("sweep time does not match the stored disable")
	}
	entries := revExpiryEntries(t, s, target)
	if len(entries) != 2 || entries[1].Subject != tempadmin.SweepSubject || entries[1].Action != tempadmin.Action ||
		entries[1].Outcome != audit.OutcomeSuccess || entries[1].Reason != "" {
		t.Fatal("want one successful expiry entry for the sweep")
	}
	rows := out.DisableNotices(t)
	if len(rows) != 1 {
		t.Errorf("expiry notices = %d, want one", len(rows))
	} else {
		n := rows[0]
		if n.Type != "break-glass.disabled" || !n.Scope.IsServer() || n.Attributes["principal.id"] != target ||
			n.Attributes["working.remaining"] != "0" || n.Severity != notify.SeverityWarning || len(n.Recipients) != 1 ||
			n.Recipients[0] != (notify.Recipient{Principal: "", Group: "", Admins: true}) || n.Subject != "" || n.Agent != "" || len(n.Links) != 0 {
			t.Error("invalid disable notice for the sweep")
		}
	}
	again, err := svc.Sweep(t.Context(), e)
	if err != nil || len(again) != 0 || revAuditTotal(t, s) != before+1 || len(out.DisableNotices(t)) != len(rows) {
		t.Fatal("the retry must keep the audit and notice counts")
	}
}
