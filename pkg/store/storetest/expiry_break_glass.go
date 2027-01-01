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
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

// revExpiryEntries returns the audit entries of the installation scope that
// name the temporary administrator id, oldest first. The entry of the creation
// of the record is the first of them.
func revExpiryEntries(t *testing.T, s RevocationStore, id string) []audit.Entry {
	t.Helper()

	page, err := s.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit entries: %v", err)
	}

	var out []audit.Entry

	for i := range page.Entries {
		if page.Entries[i].Object == tempadmin.Ref(id) {
			out = append(out, page.Entries[i])
		}
	}

	// The page holds the newest entry first.
	slices.Reverse(out)

	return out
}

// testExpiryKeepsLastBreakGlass proves that the live expiry of a temporary
// administrator never takes the last enabled break-glass account of its scope.
// The account A is a temporary administrator and the only break-glass person
// of the scope of tc.target. It holds a grant, a token and a group
// membership. An enabled break-glass account of another scope (tc.bystander)
// does not count. The expiry ends the record, and it keeps A enabled with its
// grant, token and membership, and the audit log holds one entry with the
// outcome denied and the reason principal.no-working-break-glass. The test
// fails when the update of the expiry has no condition for the last account
// (A is then disabled), and when the steps after the update revoke what the
// kept account holds.
func testExpiryKeepsLastBreakGlass(t *testing.T, s RevocationStore, tc breakGlassScopeCase) {
	t.Helper()

	revNamespaceNamed(t, s, "team")
	revNamespaceNamed(t, s, "other")

	const a, bystander = "prn-expiry-a", "prn-expiry-bystander"

	revBreakGlassIn(t, s, a, tc.target)
	revBreakGlassIn(t, s, bystander, tc.bystander)
	revBreakGlassTempAdmin(t, s, a)

	obj, fence := identity.ServerObject(), revNoFence()
	if tc.target != "" {
		obj, fence = identity.NamespaceObject(tc.target), namespace.Fence{Namespace: tc.target, FailoverVersion: 1}
	}

	revMustGrantFor(t, s, revGrantSpec{id: "grt-" + a, holder: a, obj: obj}, fence)
	revMustToken(t, s, revToken("tok-"+a, a, accesstoken.KindPersonal), 200)

	// A principal of a namespace cannot be a member of a group.
	if tc.target == "" {
		revMustGroupWithMembers(t, s, "grp-expiry", a)
	}

	if err := s.ExpireTempAdmin(t.Context(), a, revEntry(tempadmin.Ref(a), revAt(10))); err != nil {
		t.Fatalf("expiry of the last break-glass account: %v", err)
	}

	record, err := s.GetTempAdmin(t.Context(), a)
	if err != nil || record.EndedAt.IsZero() {
		t.Fatalf("record of %s = %+v, %v, want an ended record", a, record, err)
	}

	if got := countEnabledBreakGlass(t, s, a); got != 1 {
		t.Fatalf("the last break-glass account is enabled %d times after its expiry, want 1", got)
	}

	if len(disableRows(t, s, notify.ServerScope())) != 0 {
		t.Fatal("kept account received a notice")
	}
	revGrantLive(t, s, "grt-"+a)
	revTokenActive(t, s, "tok-"+a)

	if tc.target == "" {
		revWantActiveGroups(t, s, a, []string{"grp-expiry"})
	}

	entries := revExpiryEntries(t, s, a)
	if len(entries) != 2 {
		t.Fatalf("audit entries of %s = %d, want 2: the creation and the expiry that kept the account", a, len(entries))
	}

	kept := entries[1]
	if kept.Outcome != audit.OutcomeDenied || kept.Reason != maintenance.ReasonNoWorkingBreakGlass {
		t.Fatalf("entry of the expiry = outcome %q, reason %q; want denied, %q",
			kept.Outcome, kept.Reason, maintenance.ReasonNoWorkingBreakGlass)
	}
}

// testExpiryDisablesBreakGlassWithAnother proves the other side: a break-glass
// temporary administrator that is not the last one of its scope loses its
// access at the expiry, as before. The scope holds A, a temporary
// administrator, and B. The expiry of A disables A and takes its grant and
// token, and its entry has the outcome success. The test fails when the keep
// rule refuses an expiry that leaves another enabled account.
func testExpiryDisablesBreakGlassWithAnother(t *testing.T, s RevocationStore) {
	t.Helper()

	const a, b = "prn-expiry-a", "prn-expiry-b"

	revBreakGlass(t, s, a)
	revBreakGlass(t, s, b)
	revBreakGlassTempAdmin(t, s, a)
	revMustGrantFor(t, s, revGrantSpec{id: "grt-" + a, holder: a, obj: identity.ServerObject()}, revNoFence())
	revMustToken(t, s, revToken("tok-"+a, a, accesstoken.KindPersonal), 201)

	if err := s.ExpireTempAdmin(t.Context(), a, revEntry(tempadmin.Ref(a), revAt(10))); err != nil {
		t.Fatalf("expiry of a break-glass account with another enabled: %v", err)
	}

	if got := countEnabledBreakGlass(t, s, a, b); got != 1 {
		t.Fatalf("enabled break-glass accounts after the expiry = %d, want 1 (B)", got)
	}

	revPrincipalDisabled(t, s, a)
	revGrantRevoked(t, s, "grt-"+a)
	revTokenRevoked(t, s, "tok-"+a)
	revUpdatedAtIsDisabledAt(t, s, a)

	entries := revExpiryEntries(t, s, a)
	if len(entries) != 2 || entries[1].Outcome != audit.OutcomeSuccess || entries[1].Reason != "" {
		t.Fatalf("entries of %s = %+v, want the creation and an expiry with the outcome success and no reason",
			a, entries)
	}
}

// revUpdatedAtIsDisabledAt fails the test when the principal id has an update
// time other than its disable time. A disable changes the row, so both times
// must be the same, as for DisablePrincipal.
func revUpdatedAtIsDisabledAt(t *testing.T, s RevocationStore, id string) {
	t.Helper()

	got, err := s.GetPrincipal(t.Context(), id)
	if err != nil {
		t.Fatalf("get principal %q: %v", id, err)
	}

	if !got.UpdatedAt.Equal(got.DisabledAt) {
		t.Fatalf("principal %q has updated at %v and disabled at %v, want the same time",
			id, got.UpdatedAt, got.DisabledAt)
	}
}

const expiryTarget = "prn-expire-a"

// expirySweepSubject is the subject of the housekeeping principal that ends
// the temporary administrators on the schedule of the server.
const expirySweepSubject = "housekeeping:temp-admin-expiry"

func testBreakGlassSweepNotice(t *testing.T, s RevocationStore) {
	t.Helper()
	checkSweepNotice(t, s, expirySweepSubject)
}

func testHostSweepNotice(t *testing.T, s RevocationStore) {
	t.Helper()
	checkSweepNotice(t, s, tempadmin.HostSubject)
}

func seedExpiryNotice(t *testing.T, s RevocationStore) time.Time {
	t.Helper()
	revBreakGlass(t, s, expiryTarget)
	revBreakGlass(t, s, "prn-expire-b")
	revBreakGlassTempAdmin(t, s, expiryTarget)
	return revAt(2).Add(tempadmin.Lifetime + time.Minute)
}

func checkSweepNotice(t *testing.T, s RevocationStore, subject string) {
	t.Helper()
	now := seedExpiryNotice(t, s)
	svc, err := tempadmin.NewService(
		tempadmin.Config{Store: s, Reviews: nil, Now: func() time.Time { return now }, Logger: nil},
	)
	if err != nil {
		t.Fatal("create expiry service")
	}
	before := revAuditTotal(t, s)
	var e audit.Entry
	e.Channel = audit.ChannelAPI
	e.Subject = subject
	done, err := svc.Sweep(t.Context(), e)
	if err != nil || !slices.Equal(done, []string{expiryTarget}) {
		t.Fatal("want one expired account")
	}
	checkExpiredAccount(t, s, subject, now)
	again, err := svc.Sweep(t.Context(), e)
	if err != nil || len(again) != 0 || revAuditTotal(t, s) != before+1 ||
		len(disableRows(t, s, notify.ServerScope())) != 1 {
		t.Fatal("the retry must keep the audit and notice counts")
	}
}

func checkExpiredAccount(t *testing.T, s RevocationStore, subject string, now time.Time) {
	t.Helper()
	account, err := s.GetPrincipal(t.Context(), expiryTarget)
	if err != nil || !account.DisabledAt.Equal(now) {
		t.Fatal("wrong disable time")
	}
	entries := revExpiryEntries(t, s, expiryTarget)
	if len(entries) != 2 || entries[1].Subject != subject || entries[1].Action != tempadmin.Action ||
		entries[1].Outcome != audit.OutcomeSuccess ||
		entries[1].Reason != "" {
		t.Fatal("want one successful expiry entry with the original subject")
	}
	rows := disableRows(t, s, notify.ServerScope())
	if len(rows) != 1 {
		t.Fatalf("expiry notices = %d, want one", len(rows))
	}
	checkExpiryPayload(t, rows[0], now)
	checkExpiryMetadata(t, entries[1], rows[0])
}

func checkExpiryMetadata(t *testing.T, e audit.Entry, n notify.Notification) {
	t.Helper()
	for key, value := range map[string]string{"notice.type": string(n.Type), "notice.dedupe-key": n.DedupeKey, "working.remaining": "0"} {
		if !slices.ContainsFunc(e.Changes, func(c audit.Change) bool { return c.Key == key && c.New == value }) {
			t.Errorf("missing expiry audit change %s", key)
		}
	}
}

func checkExpiryPayload(t *testing.T, n notify.Notification, now time.Time) {
	t.Helper()
	purpose, ok := principal.HousekeepingPurposeNamed("temp-admin-expiry")
	if !ok {
		t.Fatal("missing expiry purpose")
	}
	want, err := principal.BreakGlassDisableNotice(expiryTarget, string(principal.KindService), purpose.ID(), now)
	if err != nil {
		t.Fatal(err)
	}
	want.Attributes["working.remaining"] = "0"
	if n.Type != notify.BreakGlassDisabled || !n.Scope.IsServer() || n.Severity != notify.SeverityWarning ||
		n.DedupeKey != want.DedupeKey ||
		n.Summary != want.Summary ||
		!maps.Equal(n.Attributes, want.Attributes) ||
		!slices.Equal(n.Recipients, want.Recipients) {
		t.Fatal("wrong expiry notice payload")
	}
	checkExpiryPrivacy(t, n)
}

func checkExpiryPrivacy(t *testing.T, n notify.Notification) {
	t.Helper()
	if n.Subject != "" || n.Agent != "" || len(n.Links) != 0 {
		t.Fatal("unexpected free text in expiry notice")
	}
}

type expiryLogin struct{}

func (expiryLogin) AuthenticateToken(context.Context, string) (identity.Principal, error) {
	var p identity.Principal
	p.Kind = identity.KindPerson
	p.Subject = "subject-" + expiryTarget
	return p, nil
}

func testExpiryRetry(t *testing.T, s RevocationStore) {
	t.Helper()
	fixture, ok := s.(interface {
		audit.ServerStore
		FailExpiryNotice(t *testing.T) func()
	})
	if !ok {
		t.Fatal("missing expiry fixture")
	}
	now := seedExpiryNotice(t, s)
	const accessID = "tok-expiry-retry"
	const grant = "grt-expiry-retry"
	revMustToken(t, s, revToken(accessID, expiryTarget, accesstoken.KindPersonal), 205)
	revMustGrantFor(t, s, revGrantSpec{id: grant, holder: expiryTarget, obj: identity.ServerObject()}, revNoFence())
	clock := func() time.Time { return now }
	auth, err := tempadmin.NewDecorator(
		tempadmin.DecoratorConfig{
			Next:             expiryLogin{},
			Records:          s,
			Principals:       s,
			Request:          nil,
			Expirer:          s,
			Audit:            fixture,
			ExpiryPrincipal:  expiryHousekeeper(t),
			ExpiryAuthorizer: allowEveryAction{},
			Now:              clock,
			Logger:           nil,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := tempadmin.NewService(tempadmin.Config{Store: s, Reviews: nil, Now: clock, Logger: nil})
	if err != nil {
		t.Fatal(err)
	}
	before := revAuditTotal(t, s)
	resume := fixture.FailExpiryNotice(t)
	refuseExpiredUse(t, auth)
	checkExpiryRollback(t, s, before)
	revTokenActive(t, s, accessID)
	revGrantLive(t, s, grant)
	var e audit.Entry
	e.Channel = audit.ChannelAPI
	e.Subject = expirySweepSubject
	done, err := svc.Sweep(t.Context(), e)
	if !errors.Is(err, tempadmin.ErrSweepIncomplete) || len(done) != 0 {
		t.Fatal("want an incomplete sweep with no success")
	}
	checkExpiryRollback(t, s, before)
	revTokenActive(t, s, accessID)
	revGrantLive(t, s, grant)
	resume()
	refuseExpiredUse(t, auth)
	refuseExpiredUse(t, auth)
	checkExpiredAccount(t, s, expirySweepSubject, now)
	revTokenRevoked(t, s, accessID)
	revGrantRevoked(t, s, grant)
	if revAuditTotal(t, s) != before+1 {
		t.Fatal("want one expiry and no sign-in entry")
	}
}

func refuseExpiredUse(t *testing.T, auth identity.Authenticator) {
	t.Helper()
	var none identity.Principal
	got, err := auth.AuthenticateToken(t.Context(), "")
	if !errors.Is(err, identity.ErrUnauthenticated) || !errors.Is(err, tempadmin.ErrExpired) ||
		got != none {
		t.Fatal("expired use must return no identity")
	}
}

func checkExpiryRollback(t *testing.T, s RevocationStore, before int64) {
	t.Helper()
	rec, err := s.GetTempAdmin(t.Context(), expiryTarget)
	if err != nil || !rec.EndedAt.IsZero() || countEnabledBreakGlass(t, s, expiryTarget) != 1 {
		t.Fatal("failed expiry changed an account or record")
	}
	if revAuditTotal(t, s) != before || len(disableRows(t, s, notify.ServerScope())) != 0 {
		t.Fatal("failed expiry left a notice or audit entry")
	}
}

func testExpiryWrongObject(t *testing.T, s RevocationStore) {
	t.Helper()
	now := seedExpiryNotice(t, s)
	checkExpiryRefusal(t, s, revEntry(tempadmin.Ref("prn-expire-b"), now))
}

func testExpiryWrongOwner(t *testing.T, s RevocationStore) {
	t.Helper()
	revBreakGlass(t, s, expiryTarget)
	revBreakGlass(t, s, "prn-expire-b")
	seedTemporaryOwner(t, s, expiryTarget, "subject-prn-expire-b")
	checkExpiryRefusal(t, s, revEntry(tempadmin.Ref(expiryTarget), revAt(2).Add(tempadmin.Lifetime)))
}

func checkExpiryRefusal(t *testing.T, s RevocationStore, e audit.Entry) {
	t.Helper()
	e.Action = tempadmin.Action
	e.Subject = expirySweepSubject
	before := revAuditTotal(t, s)
	if err := s.ExpireTempAdmin(t.Context(), expiryTarget, e); !errors.Is(err, principal.ErrBreakGlassNoticeFailed) {
		t.Fatal("want expiry identity refusal")
	}
	checkExpiryRollback(t, s, before)
}

func testExpiryDisabled(t *testing.T, s RevocationStore) {
	t.Helper()
	now := seedExpiryNotice(t, s)
	if err := disableForReplay(t, s, expiryTarget, revAt(10)); err != nil {
		t.Fatal(err)
	}
	x := revTakeExport(t, s)
	revEnter(t, s)
	if err := s.ExpireTempAdmin(t.Context(), expiryTarget, revEntry(tempadmin.Ref(expiryTarget), now)); err != nil {
		t.Fatal(err)
	}
	if len(disableRows(t, s, notify.ServerScope())) != 1 {
		t.Fatal("extra expiry notice")
	}
	if _, err := applyNoticeBackup(t, s, x, backup.PlainSwap(false)); err != nil {
		t.Fatal(err)
	}
	if len(disableRows(t, s, notify.ServerScope())) != 1 {
		t.Fatal("extra replay notice")
	}
}

func testNamespaceExpiryReplay(t *testing.T, s RevocationStore) {
	t.Helper()
	const name = "team"
	revNamespaceNamed(t, s, name)
	for _, id := range []string{"prn-bg-a", "prn-bg-b"} {
		revBreakGlassIn(t, s, id, name)
		revBreakGlassTempAdmin(t, s, id)
	}
	x := revTakeExport(t, s)
	revBreakGlassIn(t, s, "prn-bg-c", name)
	revEnter(t, s)
	for i, id := range []string{"prn-bg-a", "prn-bg-b"} {
		if err := s.ExpireTempAdmin(t.Context(), id, revEntry(tempadmin.Ref(id), revAt(10+i))); err != nil {
			t.Fatal(err)
		}
	}
	live := disableRows(t, s, notify.ServerScope())
	if len(live) != 2 {
		t.Fatal("want two live expiry notices")
	}
	restore, err := applyNoticeBackup(t, s, x, backup.PlainSwap(false))
	if err != nil {
		t.Fatal(err)
	}
	checkReplayNotice(t, s, restore, "prn-bg-a", name)
	replay := disableRows(t, s, notify.ServerScope())[0]
	if replay.DedupeKey != live[0].DedupeKey || replay.ID == live[0].ID {
		t.Fatal("wrong replay key or ID")
	}
}

func testExpiryMissingOwner(t *testing.T, s RevocationStore) {
	t.Helper()
	revBreakGlass(t, s, expiryTarget)
	revBreakGlass(t, s, "prn-expire-b")
	seedTemporaryOwner(t, s, expiryTarget, "absent-owner")
	checkExpiryRefusal(t, s, revEntry(tempadmin.Ref(expiryTarget), revAt(2).Add(tempadmin.Lifetime)))
}

func testExpiryReplayWrongObject(t *testing.T, s RevocationStore) {
	t.Helper()
	seedExpiryNotice(t, s)
	checkExpiryJournalRefusal(t, s, tempadmin.Ref("prn-expire-b"))
}

func testExpiryReplayMissingRecord(t *testing.T, s RevocationStore) {
	t.Helper()
	revBreakGlass(t, s, expiryTarget)
	revBreakGlass(t, s, "prn-expire-b")
	checkExpiryJournalRefusal(t, s, tempadmin.Ref(expiryTarget))
}

func checkExpiryJournalRefusal(t *testing.T, s RevocationStore, object string) {
	t.Helper()
	x := revTakeExport(t, s)
	revEnter(t, s)
	row := RawRevocation{
		Kind:   maintenance.RevokedTempAdmin,
		Target: expiryTarget,
		Actor:  expirySweepSubject,
		Object: object,
		AtMs:   revAt(2).Add(tempadmin.Lifetime).UnixMilli(),
	}
	if err := s.InsertRawRevocation(t.Context(), row); err != nil {
		t.Fatal("seed expiry journal")
	}
	_, err := applyNoticeBackup(t, s, x, backup.PlainSwap(false))
	if !errors.Is(err, principal.ErrBreakGlassNoticeFailed) {
		t.Fatal("want a refused expiry replay")
	}
	if countEnabledBreakGlass(t, s, expiryTarget) != 1 || len(revReplayEntries(t, s)) != 0 ||
		len(disableRows(t, s, notify.ServerScope())) != 0 {
		t.Fatal("refused replay changed live access, audit or notices")
	}
}

func testExpiryReplayMissingID(t *testing.T, s RevocationStore) {
	t.Helper()
	ctx := t.Context()
	now := seedExpiryNotice(t, s)
	x := revTakeExport(t, s)
	revEnter(t, s)
	if err := s.ExpireTempAdmin(ctx, expiryTarget, revEntry(tempadmin.Ref(expiryTarget), now)); err != nil {
		t.Fatal(err)
	}
	before := disableRows(t, s, notify.ServerScope())
	if _, err := s.StagePortable(ctx, x.sink.read, backup.WantOf(x.sum), x.files, StageAs(t, s)); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyStaging(ctx); !errors.Is(err, principal.ErrBreakGlassNoticeFailed) {
		t.Fatal("want missing restore ID refusal")
	}
	after := disableRows(t, s, notify.ServerScope())
	if len(before) != 1 || len(after) != 1 || before[0].ID != after[0].ID || len(revReplayEntries(t, s)) != 0 {
		t.Fatal("missing restore ID changed the outbox or replay log")
	}
	revPrincipalDisabled(t, s, expiryTarget)
}

func testExpiryReplayHeldKey(t *testing.T, s RevocationStore) {
	t.Helper()
	now := seedExpiryNotice(t, s)
	existing := seedExpiryKey(t, s, now)
	x := revTakeExport(t, s)
	revEnter(t, s)
	row := RawRevocation{
		Kind:   maintenance.RevokedTempAdmin,
		Target: expiryTarget,
		Actor:  expirySweepSubject,
		Object: tempadmin.Ref(expiryTarget),
		AtMs:   now.UnixMilli(),
	}
	if err := s.InsertRawRevocation(t.Context(), row); err != nil {
		t.Fatal("seed expiry journal")
	}
	restore, err := applyNoticeBackup(t, s, x, backup.PlainSwap(false))
	if err != nil {
		t.Fatal(err)
	}
	revPrincipalDisabled(t, s, expiryTarget)
	rows := disableRows(t, s, notify.ServerScope())
	if len(rows) != 1 || rows[0].ID != existing.ID || rows[0].DedupeKey != existing.DedupeKey {
		t.Fatal("replay duplicated or replaced a restored notice")
	}
	entries := revReplayEntries(t, s)
	if len(entries) != 1 || entries[0].Outcome != audit.OutcomeSuccess {
		t.Fatal("want one replay success")
	}
	checkExpiryMetadata(t, entries[0], existing)
	if !slices.ContainsFunc(
		entries[0].Changes,
		func(c audit.Change) bool { return c.Key == "restore.id" && c.New == string(restore) },
	) {
		t.Fatal("missing restore ID")
	}
}

func seedExpiryKey(t *testing.T, s RevocationStore, now time.Time) notify.Notification {
	t.Helper()
	fixture, ok := s.(interface {
		SeedExpiryNotice(t *testing.T, n notify.Notification)
	})
	if !ok {
		t.Fatal("missing expiry outbox")
	}
	purpose, ok := principal.HousekeepingPurposeNamed("temp-admin-expiry")
	if !ok {
		t.Fatal("missing expiry purpose")
	}
	n, err := principal.BreakGlassDisableNotice(expiryTarget, string(principal.KindService), purpose.ID(), now)
	if err != nil {
		t.Fatal(err)
	}
	n.Attributes["working.remaining"] = "0"
	fixture.SeedExpiryNotice(t, n)
	return n
}

// expiryHousekeeper returns the housekeeping principal that ends the
// temporary administrators.
func expiryHousekeeper(t *testing.T) identity.Principal {
	t.Helper()
	purpose, ok := principal.HousekeepingPurposeNamed("temp-admin-expiry")
	if !ok || purpose.Subject() != expirySweepSubject {
		t.Fatal("missing expiry purpose")
	}
	return principal.Housekeeping(purpose)
}
