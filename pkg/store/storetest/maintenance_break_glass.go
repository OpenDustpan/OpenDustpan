package storetest

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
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
	initial := revAuditTotal(t, s)
	if err := disableForReplay(t, s, "prn-bg1", revAt(10)); err != nil {
		t.Fatalf("disable of one of two break-glass accounts in maintenance mode: %v", err)
	}

	before := revAuditTotal(t, s)

	rows := disableRows(t, s, notify.ServerScope())
	if before != initial+1 || len(rows) != 1 || rows[0].Type != notify.BreakGlassDisabled ||
		rows[0].Attributes["principal.id"] != "prn-bg1" {
		t.Fatal("want one maintenance disable entry and notice")
	}
	err := disableForReplay(t, s, "prn-bg2", revAt(11))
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

	revBreakGlass(t, s, "prn-bg-a")
	revBreakGlass(t, s, "prn-bg-b")

	export := revTakeExport(t, s)

	revBreakGlass(t, s, "prn-bg-c")
	revEnter(t, s)

	for i, id := range []string{"prn-bg-a", "prn-bg-b"} {
		err := disableForReplay(t, s, id, revAt(10+i))
		if err != nil {
			t.Fatalf("disable of %s in maintenance mode: %v", id, err)
		}
	}

	restore, applyErr := applyNoticeBackup(t, s, export, backup.PlainSwap(false))
	if applyErr != nil {
		t.Fatalf("restore with disable: %v", applyErr)
	}
	checkReplayNotice(t, s, restore, "prn-bg-a", "")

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

	seedTemporaryOwner(t, s, id, "subject-"+id)
}

func seedTemporaryOwner(t *testing.T, s RevocationStore, id, subject string) {
	t.Helper()
	record := tempadmin.TempAdmin{
		CreatedAt:      revAt(2),
		ExpiresAt:      revAt(2).Add(tempadmin.Lifetime),
		EndedAt:        time.Time{},
		ReviewOpenedAt: time.Time{},
		PrincipalID:    id,
		Subject:        subject,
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

	restore, applyErr := applyNoticeBackup(t, s, export, backup.PlainSwap(false))
	if applyErr != nil {
		t.Fatal(applyErr)
	}
	checkReplayNotice(t, s, restore, "prn-bg-a", "")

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
		err := disableForReplay(t, s, id, revAt(10+i))
		if err != nil {
			t.Fatalf("disable of %s in maintenance mode: %v", id, err)
		}
	}

	restore, applyErr := applyNoticeBackup(t, s, export, backup.PlainSwap(false))
	if applyErr != nil {
		t.Fatalf("restore with disable: %v", applyErr)
	}
	checkReplayNotice(t, s, restore, a, tc.target)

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

	restore, applyErr := applyNoticeBackup(t, s, export, backup.PlainSwap(false))
	if applyErr != nil {
		t.Fatal(applyErr)
	}
	checkReplayNotice(t, s, restore, "prn-bg-a", "")

	if got := countEnabledBreakGlass(t, s, "prn-bg-a", "prn-bg-b"); got < 1 {
		t.Fatalf("enabled break-glass accounts after the restore = %d, want at least one", got)
	}

	revGrantRevoked(t, s, "grt-prn-bg-a")
	revTokenRevoked(t, s, "tok-prn-bg-a")
	revGrantLive(t, s, "grt-prn-bg-b")
	revTokenActive(t, s, "tok-prn-bg-b")

	revWantActiveGroups(t, s, "prn-bg-a", nil)
	revWantActiveGroups(t, s, "prn-bg-b", []string{"grp-bg"})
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

	got, err := s.ListActiveGroupIDsOf(t.Context(), id)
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

func disableForReplay(t *testing.T, s principal.RecordStore, id string, at time.Time) error {
	t.Helper()
	st, ok := s.(principal.BreakGlassNoticeStore)
	if !ok {
		t.Fatal("the store must support break-glass disable notices")
	}
	const actor = principal.NoticeActorBootstrap
	n, err := principal.BreakGlassDisableNotice(id, actor, actor, at)
	if err != nil {
		return err
	}
	return st.DisableBreakGlassWithNotice(t.Context(), id, ServerChange(at, principal.Ref(id)), n)
}

type noticeRestoreStore interface {
	backup.RestoreOperations
	backup.RestoreStaging
	DurableOperationsPort() durable.Store
}

func applyNoticeBackup(t *testing.T, s any, x revExport, d backup.SwapDecision) (backup.RestoreID, error) {
	t.Helper()
	st, ok := s.(noticeRestoreStore)
	if !ok {
		t.Fatal("the store must support durable restore")
	}
	id := mustStartRestoreOp(t, st)
	held := mustClaimRestoreOp(t, st.DurableOperationsPort(), "instance-a")
	area, err := backup.NewStagingArea(id, held.Claim.Token)
	if err != nil {
		t.Fatal(err)
	}
	in := backup.RestoreStageInput{
		Open:      x.sink.read,
		Want:      backup.WantOf(x.sum),
		Files:     x.files,
		Options:   StageAs(t, s),
		Strip:     false,
		StripMode: backup.DevStripDetect,
	}
	if _, _, err = st.StageRestore(t.Context(), area, in); err != nil {
		t.Fatal(err)
	}
	confirmFoundStay(t, st, held.Claim.Step(backup.RestoreStepSwap), id)
	_, err = st.ApplyRestoreArea(t.Context(), held.Claim.Step(backup.RestoreStepSwap), area, d)
	return id, err
}

func disableRows(t *testing.T, s RevocationStore, scope notify.Scope) []notify.Notification {
	t.Helper()
	out, ok := s.(interface {
		DisableNotices(t *testing.T, scope notify.Scope) []notify.Notification
	})
	if !ok {
		t.Fatal("the fixture must expose the disable notices")
	}
	return out.DisableNotices(t, scope)
}

func checkReplayNotice(t *testing.T, s RevocationStore, restore backup.RestoreID, id string, name namespace.Name) {
	t.Helper()
	rows := disableRows(t, s, notify.ServerScope())
	if len(rows) != 1 {
		t.Fatalf("replayed notices = %d, want one", len(rows))
	}
	n := rows[0]
	if n.Type != notify.BreakGlassDisabled || n.Attributes["restore.id"] != string(restore) ||
		n.Attributes["journal.id"] == "" ||
		n.Attributes["actor.id"] != "restore-replay" ||
		n.Attributes["working.remaining"] != "0" {
		t.Fatal("incorrect replay notice")
	}
	expected, err := principal.BreakGlassDisableNotice(
		id,
		principal.NoticeActorBootstrap,
		principal.NoticeActorBootstrap,
		revAt(10),
	)
	if err != nil || n.DedupeKey != expected.DedupeKey || n.Attributes["principal.id"] != id {
		t.Fatal("replay changed the disable key or target")
	}
	checkReplayChanges(t, s, n)
	if name != "" {
		checkNamespaceReplay(t, s, name, n)
	}
}

func checkReplayChanges(t *testing.T, s RevocationStore, n notify.Notification) {
	t.Helper()
	replay := revReplayEntries(t, s)
	if len(replay) != 2 || replay[1].Outcome != audit.OutcomeDenied ||
		replay[1].Reason != maintenance.ReasonNoWorkingBreakGlass {
		t.Fatal("want one applied entry and one floor refusal")
	}
	for _, key := range []string{"restore.id", "journal.id"} {
		if !slices.ContainsFunc(
			replay[0].Changes,
			func(c audit.Change) bool { return c.Key == key && c.New == n.Attributes[key] },
		) {
			t.Errorf("missing replay change %s", key)
		}
	}
}

func testDisableReplayWithoutID(t *testing.T, s RevocationStore) {
	t.Helper()
	ctx := t.Context()
	const target = "prn-bg-norestore"
	revBreakGlass(t, s, target)
	revBreakGlass(t, s, "prn-bg-other")
	x := revTakeExport(t, s)
	revEnter(t, s)
	if err := disableForReplay(t, s, target, revAt(10)); err != nil {
		t.Fatal(err)
	}
	before := disableRows(t, s, notify.ServerScope())
	if len(before) != 1 {
		t.Fatal("want one live notice")
	}
	if _, err := s.StagePortable(ctx, x.sink.read, backup.WantOf(x.sum), x.files, StageAs(t, s)); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyStaging(ctx); !errors.Is(err, principal.ErrBreakGlassNoticeFailed) {
		t.Fatalf("restore without an ID = %T, want notice failure", err)
	}
	revPrincipalDisabled(t, s, target)
	after := disableRows(t, s, notify.ServerScope())
	if len(after) != 1 || after[0].ID != before[0].ID || len(revReplayEntries(t, s)) != 0 {
		t.Fatal("failed replay changed the live outbox or audit")
	}
}

func checkNamespaceReplay(t *testing.T, s RevocationStore, name namespace.Name, n notify.Notification) {
	t.Helper()
	ns, err := s.GetNamespace(t.Context(), name)
	if err != nil || n.Attributes["namespace.id"] != ns.ID.String() {
		t.Fatal("wrong replay namespace")
	}
	scope := notify.NewNamespaceScope(ns.ID, name)
	rows := disableRows(t, s, scope)
	if len(rows) != 1 {
		t.Fatal("want one namespace replay")
	}
	copyNotice := rows[0]
	if !copyNotice.Scope.SameID(scope) || copyNotice.ID == n.ID || copyNotice.DedupeKey != n.DedupeKey ||
		!maps.Equal(n.Attributes, copyNotice.Attributes) || !slices.Equal(n.Recipients, copyNotice.Recipients) {
		t.Fatal("namespace replay differs from the server notice")
	}
}

// testBreakGlassDeleteInMaintenance proves that both deletes with notice of a
// break-glass account are refused in maintenance mode with
// maintenance.ErrInMaintenance: no delete, no audit entry and no notice is
// stored. The disable stays the way to remove a break-glass account there.
func testBreakGlassDeleteInMaintenance(t *testing.T, s RevocationStore) {
	t.Helper()

	const ns = namespace.Name("maintenance-delete")

	revBreakGlass(t, s, "prn-bg1")
	revBreakGlass(t, s, "prn-bg2")
	revNamespaceNamed(t, s, ns)
	revBreakGlassIn(t, s, "prn-ns1", ns)
	revBreakGlassIn(t, s, "prn-ns2", ns)

	port, ok := any(s).(principal.BreakGlassNoticeStore)
	if !ok {
		t.Fatal("the store must support break-glass notices")
	}

	revEnter(t, s)

	server, inNs := revAuditTotal(t, s), revAuditTotalIn(t, s, ns)
	notices := len(disableRows(t, s, notify.ServerScope()))
	at := revAt(10)

	const actor = principal.NoticeActorBootstrap

	n, err := principal.BreakGlassDeleteNotice("prn-bg1", actor, actor, at)
	if err != nil {
		t.Fatal(err)
	}

	err = port.DeleteBreakGlassWithNotice(t.Context(), "prn-bg1", ServerChange(at, principal.Ref("prn-bg1")), n)
	if !errors.Is(err, maintenance.ErrInMaintenance) {
		t.Fatalf("delete of a break-glass account in maintenance mode: err = %v, want ErrInMaintenance", err)
	}

	n, err = principal.BreakGlassDeleteNotice("prn-ns1", actor, actor, at)
	if err != nil {
		t.Fatal(err)
	}

	fence := namespace.Fence{Namespace: ns, FailoverVersion: 1}

	nsEntry := ServerChange(at, principal.Ref("prn-ns1"))
	nsEntry.Namespace = ns

	err = port.DeleteNamespaceBreakGlassWithNotice(t.Context(), "prn-ns1", fence, nsEntry, n)
	if !errors.Is(err, maintenance.ErrInMaintenance) {
		t.Fatalf("delete of a namespace break-glass account in maintenance mode: err = %v, want ErrInMaintenance", err)
	}

	if revAuditTotal(t, s) != server || revAuditTotalIn(t, s, ns) != inNs ||
		len(disableRows(t, s, notify.ServerScope())) != notices {
		t.Fatal("a refused delete in maintenance mode stored an audit entry or a notice")
	}

	if got := countEnabledBreakGlass(t, s, "prn-bg1", "prn-bg2", "prn-ns1", "prn-ns2"); got != 4 {
		t.Fatalf("enabled break-glass accounts after the refused deletes = %d, want 4", got)
	}
}

type namespaceReplayStore interface {
	RevocationStore
	StagedAreaStore
	RenameNamespace(t *testing.T, oldName, newName string)
	HideReplayNamespace(t *testing.T, area backup.StagingArea)
	DisableNoticeCount(t *testing.T) int
}

const replayTarget = "prn-replay-owner"

type namespaceReplay struct {
	store  namespaceReplayStore
	staged StagedArea
	owner  notify.Scope
	other  notify.Scope
}

func stageNamespaceReplay(t *testing.T, s RevocationStore) namespaceReplay {
	t.Helper()
	r, ok := s.(namespaceReplayStore)
	if !ok {
		t.Fatal("missing namespace replay fixture")
	}
	revNamespaceNamed(t, s, "team")
	owner, err := s.GetNamespace(t.Context(), "team")
	if err != nil {
		t.Fatal("read the original namespace")
	}
	revBreakGlassIn(t, s, replayTarget, "team")
	revBreakGlassIn(t, s, "prn-replay-peer", "team")
	r.RenameNamespace(t, "team", "renamed")
	revNamespaceNamed(t, s, "team")
	replacement, err := s.GetNamespace(t.Context(), "team")
	if err != nil || replacement.ID == owner.ID {
		t.Fatal("reuse the former name with a different ID")
	}
	x := StageRestoreArea(t, r)
	if err = disableForReplay(t, s, replayTarget, revAt(10)); err != nil {
		t.Fatal("disable the namespace account")
	}
	return namespaceReplay{
		store: r, staged: x, owner: notify.NewNamespaceScope(owner.ID, "renamed"),
		other: notify.NewNamespaceScope(replacement.ID, "team"),
	}
}

func testReplayNamespaceReuse(t *testing.T, s RevocationStore) {
	t.Helper()
	f := stageNamespaceReplay(t, s)
	x := f.staged
	if _, err := f.store.ApplyRestoreArea(t.Context(), x.Swap, x.Area, backup.PlainSwap(false)); err != nil {
		t.Fatal("restore the renamed namespace")
	}
	revPrincipalDisabled(t, s, replayTarget)
	rows := disableRows(t, s, notify.ServerScope())
	if len(rows) != 1 || rows[0].Attributes["namespace.id"] != f.owner.ID().String() ||
		rows[0].Attributes["restore.id"] != string(x.ID) || rows[0].Attributes["principal.id"] != replayTarget {
		t.Fatal("wrong replay owner, restore or account")
	}
	checkNamespaceReplay(t, s, f.owner.Name(), rows[0])
	if len(disableRows(t, s, f.other)) != 0 || f.store.DisableNoticeCount(t) != 2 {
		t.Fatal("the replacement namespace received a replay")
	}
}

func testReplayMissingNamespace(t *testing.T, s RevocationStore) {
	t.Helper()
	f := stageNamespaceReplay(t, s)
	x := f.staged
	server := notify.ServerScope()
	before, copyBefore := disableRows(t, s, server), disableRows(t, s, f.owner)
	if len(before) != 1 || len(copyBefore) != 1 {
		t.Fatal("want both live notices")
	}
	target := replayPrincipal(t, s, replayTarget)
	peer := replayPrincipal(t, s, "prn-replay-peer")
	f.store.HideReplayNamespace(t, x.Area)
	_, err := f.store.ApplyRestoreArea(t.Context(), x.Swap, x.Area, backup.PlainSwap(false))
	if !errors.Is(err, principal.ErrBreakGlassNoticeFailed) || !errors.Is(err, namespace.ErrNotFound) ||
		errors.Is(err, notify.ErrInvalid) {
		t.Fatal("want a missing namespace at replay")
	}
	if target != replayPrincipal(t, s, replayTarget) || peer != replayPrincipal(t, s, "prn-replay-peer") ||
		f.store.DisableNoticeCount(t) != 2 {
		t.Fatal("failed replay changed a live account or the notice count")
	}
	checkLiveCopies(t, f, before[0], copyBefore[0])
}

func checkLiveCopies(t *testing.T, f namespaceReplay, server, owner notify.Notification) {
	t.Helper()
	after, copyAfter := disableRows(t, f.store, server.Scope), disableRows(t, f.store, owner.Scope)
	if len(after) != 1 || after[0].ID != server.ID || len(copyAfter) != 1 || copyAfter[0].ID != owner.ID ||
		!maps.Equal(after[0].Attributes, server.Attributes) || !maps.Equal(copyAfter[0].Attributes, owner.Attributes) ||
		len(disableRows(t, f.store, f.other)) != 0 || len(revReplayEntries(t, f.store)) != 0 {
		t.Fatal("failed replay changed the live outbox or audit")
	}
}

func replayPrincipal(t *testing.T, s RevocationStore, id string) principal.Principal {
	t.Helper()
	p, err := s.GetPrincipal(t.Context(), id)
	if err != nil {
		t.Fatal("read the live account")
	}
	return p
}
