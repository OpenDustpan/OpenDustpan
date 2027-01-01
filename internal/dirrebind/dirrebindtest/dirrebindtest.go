// Package dirrebindtest is the conformance suite of dirrebind.Store, and of
// the lost record of session.ProviderStore.
package dirrebindtest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/dirrebind"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// Harness is what Run needs: a store that seeds the case, the same store as a
// dirrebind.Store, and the reads of the same
// database that show what a rebind wrote.
type Harness struct {
	Store    SessionStore
	Rebinder dirrebind.Store
	Configs  session.ProviderConfigStore
	Outbox   notify.Outbox
	Audit    audit.Store
	State    maintenance.Store
	// Groups returns the applier of the group claims with the mapper m,
	// NoProtectedGroups and CoverAll.
	Groups func(m principal.GroupMapper) principal.GroupClaimApplier
	// Exec runs one statement that both SQL dialects take. A suspended
	// membership has no other way in.
	Exec func(t *testing.T, statement string)
}

const (
	rebindID     = "corp-ldap"
	oldDirectory = "ldap:ldaps://ldap.example.org#entryUUID"
	newDirectory = "ldap:ldaps://ldap.new.example#entryUUID"
	newURL       = "ldaps://ldap.new.example"
)

// errRebindRefused is the refusal of the check of a case.
var errRebindRefused = errors.New("the check refused the rebind")

// Run executes the conformance suite of
// dirrebind.Store, and of the lost record of
// session.ProviderStore, against stores produced by newHarness.
func Run(t *testing.T, newHarness func(t *testing.T) Harness) {
	t.Helper()

	if newHarness == nil {
		t.Fatal("sessiontest.Run needs a store factory")
	}

	cases := []struct {
		test func(t *testing.T, h Harness)
		name string
	}{
		{name: "a rebind changes the record and ends the sessions", test: testRebind},
		{name: "a rebind writes one entry and one alert", test: testRebindRecords},
		{name: "a rebind of another provider ID changes nothing here", test: testRebindOther},
		{name: "a refused check changes nothing", test: testRebindRefusedCheck},
		{name: "a nil check and an empty rebind change nothing", test: testRebindNoCheck},
		{name: "a rebind of another kind of provider is refused", test: testRebindOtherKind},
		{name: "a rebind restores a lost record", test: testRebindLost},
		{name: "the subject attribute stays", test: testRebindSubject},
		{name: "a lost record with other principals is refused", test: testRebindLostOther},
		{name: "an entry that is not valid changes nothing", test: testRebindInvalidEntry},
		{name: "a rebind is refused in maintenance mode", test: testRebindMaintenance},
		{name: "the check gets each holder of the reach", test: testRebindHolders},
		{name: "a first binding is refused when the record was lost", test: testBindLost},
		{name: "a first binding ignores the principals of others", test: testBindNotLost},
		{name: "a deleted person and a sign-in count for a lost record", test: testBindLostRecords},
		{name: "another kind of provider cannot take a directory", test: testBindOtherTakesDirectory},
		{name: "a stored provider of another kind is refused", test: testRebindStoredKind},
		{name: "a rebind of a stored provider changes its URL", test: testRebindStored},
		{name: "a rebind to the URL of another provider is refused", test: testRebindStoredTaken},
		{name: "a provider of the configuration cannot take a stored directory", test: testRebindStaticTaken},
		{name: "a first record of a stored directory is refused", test: testBindStoredTaken},
		{name: "a stored provider cannot take the directory of a record with people", test: testRecordTaken},
		{name: "a sign-in that read the provider before a rebind gets no session", test: testStoredSessionRebind},
		{name: "a stored provider with no record or another one gets no session", test: testStoredSessionRecord},
		{name: "a rebind of a lost record keeps the attribute of the stored provider", test: testRebindStoredLost},
		{name: "a rebind refuses a record and a stored provider that differ", test: testRebindStoredDiffers},
		{name: "a sign-in through the old directory changes no membership", test: testGroupsAfterRebind},
		{name: "settings that the store cannot read stop only their provider", test: testDamagedSettings},
		{name: "a provider with settings that nobody can read is no sign-in path", test: testDamagedPath},
		{name: "each change of an LDAP provider writes one alert", test: testChangeAlerts},
		{name: "a refused change writes no alert", test: testChangeRefused},
		{name: "a change of another kind of provider writes no alert", test: testChangeOtherKind},
		{name: "a change of who can answer as the directory needs the reach", test: testChangeNeedsReach},
		{name: "an enable needs the reach of the people", test: testEnableNeedsReach},
		{name: "a create needs the reach of the people of the ID", test: testCreateNeedsReach},
		{name: "a change of an old version runs no check", test: testChangeOldVersion},
		{name: "a change of settings that nobody can read needs the reach", test: testChangeDamaged},
		{name: "a change of another setting runs no check", test: testChangeNeedsNoReach},
		{name: "a rebind to clear text names the transport of the password", test: testRebindTransport},
		{name: "a rebind counts the memberships that stay", test: testRebindKeptMemberships},
		{name: "a disable in maintenance mode writes its alert", test: testChangeMaintenance},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newHarness(t))
		})
	}
}

// SessionStore is the part of a store that the suite seeds and reads.
type SessionStore interface {
	session.Store
	session.ProviderStore
	session.ProviderSessionStore
	principal.RecordStore
}

// at returns a fixed time at minute.
func at(minute int) time.Time {
	return time.Date(2026, time.October, 15, 9, minute, 0, 0, time.UTC)
}

// entry returns a valid audit entry of the caller alice on object.
func entry(object string, when time.Time) audit.Entry {
	return audit.Entry{
		At:            when,
		Namespace:     audit.ServerScope,
		Subject:       "alice",
		IDPSubject:    "",
		TokenID:       "",
		Action:        "server:manage-principals",
		Object:        object,
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "192.0.2.1",
		UserAgent:     "dirrebindtest",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}

func wantErr(t *testing.T, what string, err, want error) {
	t.Helper()

	if !errors.Is(err, want) {
		t.Fatalf("%s: err = %v, want %v", what, err, want)
	}
}

// mustSession makes the session id of principalID at minute 5.
func mustSession(t *testing.T, s SessionStore, id, principalID string) {
	t.Helper()

	ss := session.Session{
		CreatedAt: at(5), LastSeenAt: at(5), AuthTime: at(4), EndedAt: time.Time{}, ID: id, PrincipalID: principalID,
		Provider: rebindID, EndReason: "", SignInReason: "", SourceIP: "", UserAgent: "", Generation: 1,
	}

	_, err := s.CreateSession(
		t.Context(),
		ss,
		sha256.Sum256([]byte(id)),
		entry(session.FullRef(principalID, id), at(5)),
	)
	if err != nil {
		t.Fatalf("create session %q: %v", id, err)
	}
}

// mustGet returns the session ses-1.
func mustGet(t *testing.T, s SessionStore) session.Session {
	t.Helper()

	got, err := s.GetSession(t.Context(), "ses-1")
	if err != nil {
		t.Fatalf("get session ses-1: %v", err)
	}

	return got
}

// storedAlerts returns the notifications of the installation.
func storedAlerts(t *testing.T, h Harness) []notify.Notification {
	t.Helper()

	got, err := h.Outbox.After(t.Context(), notify.ServerScope(), 0, 100)
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}

	return got
}

// allowRebind is a check that allows each caller.
func allowRebind(context.Context, principal.GroupReads, []string, []string) error { return nil }

// newRebind returns the rebind of rebindID to the new directory at minute 30.
func newRebind(t *testing.T) dirrebind.Rebind {
	t.Helper()

	return newRebindWith(t, "")
}

// newRebindWith returns newRebind with the subject attribute subject.
func newRebindWith(t *testing.T, subject string) dirrebind.Rebind {
	t.Helper()

	r, err := dirrebind.New(rebindID, newURL, subject, "the directory moved", at(30))
	if err != nil {
		t.Fatalf("new rebind: %v", err)
	}

	return r
}

// rebindEntry is the entry of the caller before the store completes it.
func rebindEntry() audit.Entry {
	return entry("x", at(30))
}

// mustSubject creates the person id with subject and source, made at minute 0.
func mustSubject(t *testing.T, s SessionStore, id, subject string, source principal.Source) {
	t.Helper()

	p := principal.Principal{
		CreatedAt: at(0), UpdatedAt: at(0), DisabledAt: time.Time{}, ID: id, Subject: subject,
		DisplayName: id, Kind: principal.KindPerson, Source: source, Namespace: "", GroupCount: 0, BreakGlass: false,
	}

	e := entry(principal.Ref(id), at(0))

	if err := s.CreatePrincipal(t.Context(), p, e); err != nil {
		t.Fatalf("create principal %q: %v", id, err)
	}
}

// mustBind records binding for id.
func mustBind(t *testing.T, s SessionStore, id, binding string) {
	t.Helper()

	if got, err := s.BindProvider(t.Context(), id, binding, at(1)); err != nil || got != binding {
		t.Fatalf("bind %s = %q, %v, want %q", id, got, err, binding)
	}
}

// recordOf returns the binding of id. It offers a binding that is not the
// record, so the call must not be the first one for id.
func recordOf(t *testing.T, s SessionStore, id string) string {
	t.Helper()

	got, err := s.BindProvider(t.Context(), id, "ldap:ldaps://probe.example#entryUUID", at(40))
	if err != nil {
		t.Fatalf("read the record of %s: %v", id, err)
	}

	return got
}

// boundPerson records the old directory and makes one person of it with the
// session ses-1.
func boundPerson(t *testing.T, h Harness) {
	t.Helper()

	mustBind(t, h.Store, rebindID, oldDirectory)
	mustSubject(t, h.Store, "prn-1", rebindID+":one", principal.SourceLDAP)
	mustSession(t, h.Store, "ses-1", "prn-1")
}

// wantUntouched checks that a refused rebind changed nothing after
// boundPerson.
func wantUntouched(t *testing.T, h Harness, entries int) {
	t.Helper()

	if got := recordOf(t, h.Store, rebindID); got != oldDirectory {
		t.Errorf("record = %q, want %q", got, oldDirectory)
	}

	if got := mustGet(t, h.Store); !got.EndedAt.IsZero() {
		t.Error("the session ended, want it active")
	}

	if got := len(serverEntries(t, h)); got != entries {
		t.Errorf("audit entries = %d, want %d", got, entries)
	}

	if got := storedAlerts(t, h); len(got) != 0 {
		t.Errorf("alerts = %d, want 0", len(got))
	}
}

// serverEntries returns the audit entries of the installation.
func serverEntries(t *testing.T, h Harness) []audit.Entry {
	t.Helper()

	l, err := h.Audit.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit log: %v", err)
	}

	return l.Entries
}

func testRebind(t *testing.T, h Harness) {
	t.Helper()
	boundPerson(t, h)

	res, err := h.Rebinder.RebindDirectory(t.Context(), newRebind(t), rebindEntry(), allowRebind)
	if err != nil {
		t.Fatalf("rebind: %v", err)
	}

	want := dirrebind.Result{
		KeptMemberships: 0, OldTransport: "", NewTransport: "",
		OldURL: "ldaps://ldap.example.org", NewURL: newURL, Subject: "entryUUID", SubjectWritten: false,
		SessionsEnded: 1, Principals: 1,
	}
	if res != want {
		t.Errorf("result = %+v, want %+v", res, want)
	}

	if got := recordOf(t, h.Store, rebindID); got != newDirectory {
		t.Errorf("record = %q, want %q", got, newDirectory)
	}

	if got := mustGet(t, h.Store); !got.EndedAt.Equal(at(30)) || got.EndReason != session.ReasonEnded {
		t.Errorf("session ended at %v with %q, want at minute 30 with %q", got.EndedAt, got.EndReason,
			session.ReasonEnded)
	}
}

func testRebindRecords(t *testing.T, h Harness) {
	t.Helper()
	boundPerson(t, h)

	if _, err := h.Rebinder.RebindDirectory(t.Context(), newRebind(t), rebindEntry(), allowRebind); err != nil {
		t.Fatalf("rebind: %v", err)
	}

	checkRebindEntry(t, h)
	checkRebindAlert(t, h)
}

// checkRebindEntry checks the audit entry of the rebind of rebindID.
func checkRebindEntry(t *testing.T, h Harness) {
	t.Helper()

	entries := serverEntries(t, h)
	i := slices.IndexFunc(entries, func(e audit.Entry) bool { return e.Object == "sign-in-provider:"+rebindID })

	if i < 0 {
		t.Fatal("the rebind wrote no audit entry")
	}

	e := entries[i]
	if e.Reason != "the directory moved" || e.Subject != "alice" || e.Outcome != audit.OutcomeSuccess {
		t.Errorf("entry = %+v, want the reason, the caller and a success", e)
	}

	j := slices.IndexFunc(e.Changes, func(c audit.Change) bool { return c.Key == dirrebind.AuditKeyDirectoryURL })
	if j < 0 || e.Changes[j].Old == nil || *e.Changes[j].Old != "ldaps://ldap.example.org" ||
		e.Changes[j].New != newURL {
		t.Errorf("changes = %+v, want the old and the new URL", e.Changes)
	}
}

// checkRebindAlert checks the one alert of the rebind of rebindID.
func checkRebindAlert(t *testing.T, h Harness) {
	t.Helper()

	alerts := storedAlerts(t, h)
	if len(alerts) != 1 {
		t.Fatalf("alerts = %d, want 1", len(alerts))
	}

	n := alerts[0]
	if n.Type != notify.SignInProviderRebound || n.Severity != notify.SeverityCritical ||
		!strings.Contains(n.Summary, "alice") || !strings.Contains(n.Summary, rebindID) ||
		!strings.Contains(n.Summary, newURL) || len(n.Recipients) != 1 || !n.Recipients[0].Admins {
		t.Errorf("alert = %+v, want a critical one for the administrators with the caller, the ID and the URL", n)
	}
}

func testRebindOther(t *testing.T, h Harness) {
	t.Helper()

	// The ID of each of these is close to rebindID: one is a prefix of it.
	for _, id := range []string{"corp", "corp-ldap2"} {
		person := "prn-" + id

		mustBind(t, h.Store, id, oldDirectory)
		mustSubject(t, h.Store, person, id+":one", principal.SourceLDAP)
		mustSession(t, h.Store, "ses-"+id, person)
	}

	boundPerson(t, h)

	if _, err := h.Rebinder.RebindDirectory(t.Context(), newRebind(t), rebindEntry(), allowRebind); err != nil {
		t.Fatalf("rebind: %v", err)
	}

	for _, id := range []string{"corp", "corp-ldap2"} {
		if got := recordOf(t, h.Store, id); got != oldDirectory {
			t.Errorf("record of %s = %q, want %q", id, got, oldDirectory)
		}

		got, err := h.Store.GetSession(t.Context(), "ses-"+id)
		if err != nil || !got.EndedAt.IsZero() {
			t.Errorf("session of %s = %+v, %v, want it active", id, got, err)
		}
	}
}

func testRebindRefusedCheck(t *testing.T, h Harness) {
	t.Helper()
	boundPerson(t, h)

	before := len(serverEntries(t, h))
	refuse := func(context.Context, principal.GroupReads, []string, []string) error { return errRebindRefused }

	_, err := h.Rebinder.RebindDirectory(t.Context(), newRebind(t), rebindEntry(), refuse)
	wantErr(t, "a refused check", err, errRebindRefused)
	wantUntouched(t, h, before)
}

func testRebindNoCheck(t *testing.T, h Harness) {
	t.Helper()
	boundPerson(t, h)

	before := len(serverEntries(t, h))

	_, err := h.Rebinder.RebindDirectory(t.Context(), newRebind(t), rebindEntry(), nil)
	wantErr(t, "a nil check", err, session.ErrInvalidProvider)

	var empty dirrebind.Rebind

	_, err = h.Rebinder.RebindDirectory(t.Context(), empty, rebindEntry(), allowRebind)
	wantErr(t, "an empty rebind", err, session.ErrInvalidProvider)
	wantUntouched(t, h, before)
}

func testRebindOtherKind(t *testing.T, h Harness) {
	t.Helper()

	const issuer = "https://idp.example"

	mustBind(t, h.Store, rebindID, issuer)
	mustSubject(t, h.Store, "prn-1", rebindID+":one", principal.SourceOIDC)

	_, err := h.Rebinder.RebindDirectory(t.Context(), newRebind(t), rebindEntry(), allowRebind)
	wantErr(t, "the ID of an OpenID Connect provider", err, dirrebind.ErrNotDirectory)

	if got := recordOf(t, h.Store, rebindID); got != issuer {
		t.Errorf("record = %q, want %q", got, issuer)
	}
}

func testRebindLost(t *testing.T, h Harness) {
	t.Helper()

	_, err := h.Rebinder.RebindDirectory(t.Context(), newRebind(t), rebindEntry(), allowRebind)
	wantErr(t, "an unknown provider ID", err, session.ErrProviderNotFound)

	mustSubject(t, h.Store, "prn-1", rebindID+":one", principal.SourceLDAP)
	mustSubject(t, h.Store, "prn-2", rebindID+":two", principal.SourceLocal)

	_, err = h.Rebinder.RebindDirectory(t.Context(), newRebind(t), rebindEntry(), allowRebind)
	wantErr(t, "a lost record with no subject attribute", err, dirrebind.ErrSubjectMissing)

	res, err := h.Rebinder.RebindDirectory(t.Context(), newRebindWith(t, "entryUUID"), rebindEntry(), allowRebind)
	if err != nil {
		t.Fatalf("rebind of a lost record: %v", err)
	}

	if res.OldURL != "" || res.Principals != 2 {
		t.Errorf("result = %+v, want no old URL and 2 principals", res)
	}

	if got := recordOf(t, h.Store, rebindID); got != newDirectory {
		t.Errorf("record = %q, want %q", got, newDirectory)
	}

	written := slices.ContainsFunc(serverEntries(t, h), func(e audit.Entry) bool {
		return slices.ContainsFunc(e.Changes, func(c audit.Change) bool {
			return c.Key == dirrebind.AuditKeySubject && c.Old == nil && c.New == "entryUUID"
		})
	})
	if !written {
		t.Error("no audit entry has the subject attribute that the rebind wrote")
	}
}

// testRebindSubject proves that a rebind keeps the recorded subject attribute
// and refuses another one, with no change.
func testRebindSubject(t *testing.T, h Harness) {
	t.Helper()

	const guid = "ldap:ldaps://ldap.example.org#objectGUID"

	mustBind(t, h.Store, rebindID, guid)

	_, err := h.Rebinder.RebindDirectory(t.Context(), newRebindWith(t, "entryUUID"), rebindEntry(), allowRebind)
	wantErr(t, "another subject attribute", err, dirrebind.ErrSubjectFixed)

	if got := recordOf(t, h.Store, rebindID); got != guid {
		t.Errorf("record = %q, want %q", got, guid)
	}

	if _, err := h.Rebinder.RebindDirectory(t.Context(), newRebind(t), rebindEntry(), allowRebind); err != nil {
		t.Fatalf("rebind: %v", err)
	}

	if got, want := recordOf(t, h.Store, rebindID), "ldap:"+newURL+"#objectGUID"; got != want {
		t.Errorf("record = %q, want %q", got, want)
	}
}

func testRebindLostOther(t *testing.T, h Harness) {
	t.Helper()

	mustSubject(t, h.Store, "prn-1", rebindID+":one", principal.SourceLDAP)
	mustSubject(t, h.Store, "prn-2", rebindID+":two", principal.SourceOIDC)

	_, err := h.Rebinder.RebindDirectory(t.Context(), newRebind(t), rebindEntry(), allowRebind)
	wantErr(t, "a lost record with an OpenID Connect person", err, dirrebind.ErrNotDirectory)
}

func testRebindInvalidEntry(t *testing.T, h Harness) {
	t.Helper()
	boundPerson(t, h)

	before := len(serverEntries(t, h))
	e := rebindEntry()
	e.Subject = ""

	if _, err := h.Rebinder.RebindDirectory(t.Context(), newRebind(t), e, allowRebind); err == nil {
		t.Fatal("a rebind with an entry of no caller succeeded, want an error")
	}

	wantUntouched(t, h, before)
}

func testRebindMaintenance(t *testing.T, h Harness) {
	t.Helper()
	boundPerson(t, h)

	before := len(serverEntries(t, h))

	if err := h.State.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
		t.Fatalf("enter maintenance mode: %v", err)
	}

	_, err := h.Rebinder.RebindDirectory(t.Context(), newRebind(t), rebindEntry(), allowRebind)
	wantErr(t, "a rebind in maintenance mode", err, maintenance.ErrInMaintenance)
	wantUntouched(t, h, before)
}

// seedHolders gives prn-2 and prn-other a grant, puts prn-1 into an active and
// a suspended membership and into one that ended, and maps two groups.
func seedHolders(t *testing.T, h Harness) {
	t.Helper()

	for _, id := range []string{"prn-2", "prn-other"} {
		h.Exec(t, `INSERT INTO grants (id, subject, subject_kind, subject_id, role, object, target, object_kind,
			created_at_ms) VALUES ('grt-`+id+`', 'principal:`+id+`', 'principal', '`+id+`', 'viewer', '@server',
			'@server', 'installation', 1)`)
	}

	for _, id := range []string{"active", "ended", "mapped", "other", "suspended"} {
		h.Exec(t, `INSERT INTO principal_groups (id, name, name_key, created_at_ms, updated_at_ms)
			VALUES ('grp-`+id+`', '`+id+`', '`+id+`', 1, 1)`)
	}

	const member = `INSERT INTO group_members (group_id, principal_id, added_at_ms, removed_at_ms, state,
		suspended_at_ms) VALUES `

	h.Exec(t, member+`('grp-active', 'prn-1', 1, NULL, 'active', 0)`)
	h.Exec(t, member+`('grp-ended', 'prn-1', 1, 2, 'active', 0)`)
	h.Exec(t, member+`('grp-other', 'prn-other', 1, NULL, 'active', 0)`)
	h.Exec(t, member+`('grp-suspended', 'prn-1', 1, NULL, 'suspended', 2)`)

	const mapping = `INSERT INTO group_mappings (source, source_id, claim_value, group_id, created_by, created_at_ms)
		VALUES `

	h.Exec(t, mapping+`('identity-provider', '`+rebindID+`', 'a', 'grp-mapped', 'admin', 1)`)
	h.Exec(t, mapping+`('identity-provider', 'corp', 'a', 'grp-other', 'admin', 1)`)
}

// testRebindTransport proves that the entry of a rebind of a stored provider tells when
// the bind password goes in clear text from now on, and only then.
func testRebindTransport(t *testing.T, h Harness) {
	t.Helper()

	p := newStored(1)
	p.Directory = bytes.Replace(p.Directory, []byte(`"startTLS":true`), []byte(`"startTLS":false`), 1)
	createStored(t, h, p)

	for i, tc := range []struct{ url, want string }{
		{"ldaps://second.example.org", ""},
		{"ldap://third.example.org", "TLS to clear text"},
		{"ldap://fourth.example.org", ""},
		{"ldaps://fifth.example.org", "clear text to TLS"},
	} {
		r, err := dirrebind.New(rebindID, tc.url, "", "moved", at(40+i))
		if err != nil {
			t.Fatalf("new rebind: %v", err)
		}

		if _, err = h.Rebinder.RebindDirectory(t.Context(), r, rebindEntry(), allowRebind); err != nil {
			t.Fatalf("rebind to %s: %v", tc.url, err)
		}

		got := ""

		for _, c := range serverEntries(t, h)[0].Changes {
			if c.Key == "ldap.bindPasswordTransport" {
				got = *c.Old + " to " + c.New
			}
		}

		if got != tc.want {
			t.Errorf("transport in the entry of the rebind to %s = %q, want %q", tc.url, got, tc.want)
		}
	}
}

// testRebindKeptMemberships proves that the result of a rebind counts the memberships
// that sign-ins through the provider gave and that did not end, and that they stay.
func testRebindKeptMemberships(t *testing.T, h Harness) {
	t.Helper()
	boundPerson(t, h)
	mustSubject(t, h.Store, "prn-other", "corp:one", principal.SourceLDAP)
	seedHolders(t, h)

	h.Exec(t, `UPDATE group_members SET source = 'ldap', source_id = '`+rebindID+`'
		WHERE group_id IN ('grp-ended', 'grp-suspended')`)
	h.Exec(t, `UPDATE group_members SET source = 'ldap', source_id = 'corp' WHERE group_id = 'grp-other'`)
	h.Exec(t, `UPDATE group_members SET source = 'scim', source_id = '`+rebindID+`' WHERE group_id = 'grp-active'`)

	for range 2 {
		got, err := h.Rebinder.RebindDirectory(t.Context(), newRebind(t), rebindEntry(), allowRebind)
		if err != nil {
			t.Fatalf("rebind: %v", err)
		}

		if got.KeptMemberships != 1 {
			t.Errorf("kept memberships = %d, want the suspended one: not an ended one, one of another source, "+
				"or one of another provider", got.KeptMemberships)
		}
	}
}

func testRebindHolders(t *testing.T, h Harness) {
	t.Helper()
	boundPerson(t, h)
	mustSubject(t, h.Store, "prn-2", rebindID+":two", principal.SourceLDAP)
	mustSubject(t, h.Store, "prn-other", "corp:one", principal.SourceLDAP)

	seedHolders(t, h)

	var gotPrincipals, gotGroups []string

	check := func(_ context.Context, r principal.GroupReads, principals, groups []string) error {
		if r == nil {
			t.Error("the check got no reads")
		}

		gotPrincipals, gotGroups = principals, groups

		return nil
	}

	if _, err := h.Rebinder.RebindDirectory(t.Context(), newRebind(t), rebindEntry(), check); err != nil {
		t.Fatalf("rebind: %v", err)
	}

	if want := []string{"prn-2"}; !slices.Equal(gotPrincipals, want) {
		t.Errorf("principals = %q, want %q", gotPrincipals, want)
	}

	if want := []string{"grp-active", "grp-mapped", "grp-suspended"}; !slices.Equal(gotGroups, want) {
		t.Errorf("groups = %q, want %q", gotGroups, want)
	}
}

func testBindLost(t *testing.T, h Harness) {
	t.Helper()
	mustSubject(t, h.Store, "prn-1", rebindID+":one", principal.SourceLDAP)

	got, err := h.Store.BindProvider(t.Context(), rebindID, newDirectory, at(1))
	wantErr(t, "a first binding with a person of a sign-in", err, session.ErrBindingLost)

	if got != "" {
		t.Errorf("answer = %q, want none", got)
	}

	// The refused call wrote no record: the next one is refused too.
	_, err = h.Store.BindProvider(t.Context(), rebindID, newDirectory, at(2))
	wantErr(t, "the second call", err, session.ErrBindingLost)
}

func testBindNotLost(t *testing.T, h Harness) {
	t.Helper()

	// An administrator made this person before the first start. A person of
	// another provider does not count.
	mustSubject(t, h.Store, "prn-1", rebindID+":one", principal.SourceLocal)
	mustSubject(t, h.Store, "prn-2", "corp:one", principal.SourceLDAP)
	mustBind(t, h.Store, rebindID, oldDirectory)

	// The rule is the same for the first start of an OpenID Connect provider.
	mustSubject(t, h.Store, "prn-3", "idp:one", principal.SourceLocal)
	mustBind(t, h.Store, "idp", "https://idp.example")
}

// testBindLostRecords proves which principals show that an ID had a directory.
func testBindLostRecords(t *testing.T, h Harness) {
	t.Helper()
	mustSubject(t, h.Store, "prn-1", rebindID+":one", principal.SourceLDAP)
	h.Exec(t, `UPDATE principals SET deleted_at_ms = 1 WHERE id = 'prn-1'`)

	_, err := h.Store.BindProvider(t.Context(), rebindID, newDirectory, at(1))
	wantErr(t, "a deleted person", err, session.ErrBindingLost)

	mustSubject(t, h.Store, "prn-2", "made:one", principal.SourceLocal)
	h.Exec(t, `UPDATE principals SET last_sign_in_at_ms = 1 WHERE id = 'prn-2'`)

	_, err = h.Store.BindProvider(t.Context(), "made", newDirectory, at(1))
	wantErr(t, "a person of an administrator who signed in", err, session.ErrBindingLost)
}

// testBindOtherTakesDirectory proves that an issuer cannot take the people of
// a provider whose record was lost: people of a directory, people that an
// administrator made and who signed in, and people of another issuer.
func testBindOtherTakesDirectory(t *testing.T, h Harness) {
	t.Helper()
	mustSubject(t, h.Store, "prn-1", rebindID+":one", principal.SourceLDAP)

	for _, binding := range []string{"https://idp.example", "oauth:https://idp.example/user"} {
		_, err := h.Store.BindProvider(t.Context(), rebindID, binding, at(1))
		wantErr(t, binding, err, session.ErrProviderHasPeople)
	}

	mustSubject(t, h.Store, "prn-2", "made:one", principal.SourceLocal)
	h.Exec(t, `UPDATE principals SET last_sign_in_at_ms = 1 WHERE id = 'prn-2'`)
	mustSubject(t, h.Store, "prn-3", "idp:one", principal.SourceOIDC)

	// A break-glass account signs in with a passkey and no provider. A provider
	// with the prefix of its subject would sign in as this account.
	mustSubject(t, h.Store, "prn-4", "spare:one", principal.SourceLocal)
	h.Exec(t, `UPDATE principals SET break_glass = (1 = 1), last_sign_in_at_ms = 1 WHERE id = 'prn-4'`)

	for _, id := range []string{"made", "idp", "spare"} {
		_, err := h.Store.BindProvider(t.Context(), id, "https://idp.example", at(1))
		wantErr(t, id, err, session.ErrProviderHasPeople)
	}

	// A stored provider binds in the transaction of the create, through a
	// different adapter from the providers of the configuration.
	e := entry(session.ProviderRef(rebindID), at(0))
	err := h.Configs.CreateProviderConfig(t.Context(), storedOIDC(), e, allowRebind)
	wantErr(t, "a stored issuer", err, session.ErrProviderHasPeople)
	_, err = h.Configs.GetProviderConfig(t.Context(), rebindID)
	wantErr(t, "no provider after the refusal", err, session.ErrProviderNotFound)

	// The refused calls wrote no record, so a rebind restores the directory.
	_, err = h.Rebinder.RebindDirectory(t.Context(), newRebindWith(t, "entryUUID"), rebindEntry(), allowRebind)
	if err != nil {
		t.Fatalf("rebind: %v", err)
	}
}

// testRebindStoredKind proves that the store gives the mode of a stored
// provider to the rule.
func testRebindStoredKind(t *testing.T, h Harness) {
	t.Helper()

	p := storedOIDC()
	e := entry(session.ProviderRef(rebindID), at(0))
	if err := h.Configs.CreateProviderConfig(t.Context(), p, e, allowRebind); err != nil {
		t.Fatalf("store the provider: %v", err)
	}

	// Creating the OIDC provider now records its issuer. Simulate a restore
	// with the old LDAP binding so only the stored mode prevents the rebind.
	h.Exec(t, "UPDATE oidc_providers SET issuer = '"+oldDirectory+"' WHERE provider_id = '"+rebindID+"'")
	boundPerson(t, h)

	_, err := h.Rebinder.RebindDirectory(t.Context(), newRebind(t), rebindEntry(), allowRebind)
	wantErr(t, "a stored OpenID Connect provider", err, dirrebind.ErrNotDirectory)
}

// storedOIDC returns a stored OpenID Connect provider with the directory ID.
func storedOIDC() session.ProviderConfig {
	return session.ProviderConfig{
		CreatedAt:    at(0),
		UpdatedAt:    at(0),
		ID:           rebindID,
		Directory:    nil,
		Mode:         session.ModeOIDC,
		Issuer:       "https://idp.example",
		DisplayName:  "Corp",
		ClientID:     "dustpan",
		SealedSecret: []byte("sealed"),
		Scopes:       []string{"profile"},
		OAuth: session.OAuthSettings{
			AuthorizationURL: "", TokenURL: "", UserinfoURL: "", NameClaim: "", UsernameClaim: "",
			EmailClaim: "",
		},
		CASServerURL:         "",
		CASSubjectAttribute:  "",
		HeaderIssuer:         "",
		HeaderAudience:       "",
		HeaderKeyURL:         "",
		HeaderPreset:         "",
		HeaderName:           "",
		HeaderSignerARN:      "",
		HeaderClientID:       "",
		HeaderTrustedProxies: nil,
		Unreadable:           nil,
		Version:              1,
		AutoCreate:           true,
		Enabled:              true,
	}
}
