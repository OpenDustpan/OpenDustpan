package server_test

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// floorSeedTime is the time of the seed of the group floor tests.
func floorSeedTime() time.Time {
	return time.Date(2026, time.October, 13, 12, 0, 0, 0, time.UTC)
}

// seedFloorGroup stores the group grp-floor with the grant of the site
// administrator role, and one working break-glass person with a passkey and
// no direct grant for each subject. Each person is a member of the group, so
// the person works only through the group.
func (f accessFixture) seedFloorGroup(t *testing.T, subjects ...string) {
	t.Helper()

	ctx := t.Context()
	at := floorSeedTime()

	grp := principal.Group{
		CreatedAt: at, UpdatedAt: at, ID: "grp-floor", Name: "floor", Description: "",
		Source: principal.SourceLocal, MemberCount: 0, ClosedToIdentityProvider: false,
	}
	if err := f.store.CreateGroup(ctx, grp, storetest.ServerChange(at, "group:grp-floor")); err != nil {
		t.Fatalf("create the group: %v", err)
	}

	grant := access.Grant{
		ExpiresAt: nil,
		CreatedAt: at, Condition: nil, Object: identity.ServerObject(), ID: "grt-floor",
		Role: access.RoleSiteAdministrator, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectGroup, ID: "grp-floor"},
	}

	fence, e := storetest.GrantWrite(t, f.store, identity.ServerObject(), at, "grant:grt-floor")
	if err := f.store.CreateGrant(ctx, grant, fence, e, nil); err != nil {
		t.Fatalf("grant the group: %v", err)
	}

	for _, subject := range subjects {
		id := "prn-" + subject

		prn := principal.Principal{
			CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{},
			ID: id, Subject: subject, DisplayName: "", Kind: principal.KindPerson,
			Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: true,
		}
		if err := f.store.CreatePrincipal(ctx, prn, storetest.ServerChange(at, "principal:"+id)); err != nil {
			t.Fatalf("seed break-glass principal: %v", err)
		}

		passkey := mfa.Passkey{
			CreatedAt: at, LastUsedAt: time.Time{}, SuspendedAt: time.Time{},
			ID: "pky-" + subject, PersonID: id, Name: "key",
			CredentialID: []byte("credential-" + subject), PublicKey: mfatest.ValidPublicKey(),
			Transports: nil, AAGUID: [16]byte{}, SignCount: 0, BackupEligible: false,
		}
		_, addErr := f.store.AddPasskey(
			ctx,
			passkey,
			0,
			storetest.ServerChange(at, "passkey:"+passkey.ID),
		)
		if addErr != nil {
			t.Fatalf("seed passkey: %v", addErr)
		}

		mem := principal.Membership{
			AddedAt: at, SuspendedAt: time.Time{}, GroupID: "grp-floor", PrincipalID: id,
			Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive,
			Pinned: false,
		}
		change := storetest.ServerChange(at, "group:grp-floor#member:"+id)
		allow := principal.MemberCheck(func(_ context.Context, _ principal.GroupReads) error { return nil })

		if err := f.store.AddMember(ctx, mem, change, allow, nil); err != nil {
			t.Fatalf("add member: %v", err)
		}
	}
}

// seedAdministratorWithProvider stores a site administrator who can sign in
// through an identity provider of the configuration. So the floor of the
// break-glass accounts refuses a write, and not the guard of the last site
// administrator.
func (f accessFixture) seedAdministratorWithProvider(t *testing.T) {
	t.Helper()

	at := f.sessions.Now()
	prn := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{},
		ID: "prn-keeper", Subject: "corp:keeper", DisplayName: "", Kind: principal.KindPerson,
		Source: principal.SourceOIDC, Namespace: "", GroupCount: 0, BreakGlass: false,
	}

	err := f.store.CreatePrincipal(t.Context(), prn, storetest.ServerChange(at, "principal:prn-keeper"))
	if err != nil {
		t.Fatalf("seed the administrator with a provider: %v", err)
	}

	f.grant(t, "keeper", access.RoleSiteAdministrator, identity.ServerObject())
	f.store.SetSignInFacts(signinpath.NewFacts([]string{"corp"}, nil))
}

// wantOneGroupRefusal fails the test unless the scope holds exactly one
// denied entry of the group management on object, with the reason
// principal.no-working-break-glass.
func wantOneGroupRefusal(t *testing.T, f accessFixture, scope namespace.Name, object string) {
	t.Helper()

	listing, err := f.store.List(t.Context(), scope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list server entries: %v", err)
	}

	var failures []audit.Entry

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Outcome == audit.OutcomeDenied && e.Action == string(identity.ActionServerManageGroups) &&
			e.Object == object {
			failures = append(failures, *e)
		}
	}

	if len(failures) != 1 {
		t.Fatalf("denied entries of the group write on %s = %+v, want one", object, failures)
	}

	if failures[0].Reason != errcode.PrincipalNoWorkingBreakGlass {
		t.Fatalf("reason = %q, want %q", failures[0].Reason, errcode.PrincipalNoWorkingBreakGlass)
	}
}

// wantNoDeniedGroupEntry fails the test when the scope @server holds a denied
// entry of the group management on object.
func wantNoDeniedGroupEntry(t *testing.T, f accessFixture, object string) {
	t.Helper()

	denied := floorEntries(t, f.store, identity.ActionServerManageGroups, audit.OutcomeDenied, object)
	if len(denied) != 0 {
		t.Fatalf("denied entries on %s = %+v, want none", object, denied)
	}
}

// TestBreakGlassFloorGroupWrites proves that the removal of a member and the
// delete of a group, when they leave fewer than two working break-glass
// accounts, answer 409 with the catalog code, keep the member and the group,
// and write one denied entry with the same code as its reason. The same
// writes work when two accounts stay, and the accepted removal writes one
// audit entry with the action and the object of the write.
func TestBreakGlassFloorGroupWrites(t *testing.T) {
	t.Parallel()

	t.Run("remove a member below the floor", func(t *testing.T) {
		t.Parallel()

		f := newAccessFixture(t)
		f.seed(t, "boss", access.RoleSiteAdministrator, identity.ServerObject())
		f.seedFloorGroup(t, "bg-a", "bg-b")

		var answer errorAnswer

		f.as(t, "boss",
			apiCall{http.MethodDelete, "/api/server/groups/grp-floor/members/prn-bg-a", "", http.StatusConflict},
			&answer)

		if answer.ErrorCode != errcode.PrincipalNoWorkingBreakGlass {
			t.Fatalf("error code = %q, want %q", answer.ErrorCode, errcode.PrincipalNoWorkingBreakGlass)
		}

		if got := floorMemberCount(t, f); got != 2 {
			t.Fatalf("members after the refused removal = %d, want 2", got)
		}

		wantOneGroupRefusal(t, f, audit.ServerScope, "group:grp-floor#member:prn-bg-a")
	})

	t.Run("delete a group below the floor", func(t *testing.T) {
		t.Parallel()

		f := newAccessFixture(t)
		f.seed(t, "boss", access.RoleSiteAdministrator, identity.ServerObject())
		f.seedAdministratorWithProvider(t)
		f.seedFloorGroup(t, "bg-a", "bg-b")

		var answer errorAnswer

		f.as(t, "boss",
			apiCall{http.MethodDelete, "/api/server/groups/grp-floor", "", http.StatusConflict}, &answer)

		if answer.ErrorCode != errcode.PrincipalNoWorkingBreakGlass {
			t.Fatalf("error code = %q, want %q", answer.ErrorCode, errcode.PrincipalNoWorkingBreakGlass)
		}

		if _, err := f.store.GetGroup(t.Context(), "grp-floor"); err != nil {
			t.Fatalf("group after the refused delete: %v, want the group to stay", err)
		}

		wantOneGroupRefusal(t, f, audit.ServerScope, "group:grp-floor")
	})

	t.Run("remove a member that leaves two", func(t *testing.T) {
		t.Parallel()

		f := newAccessFixture(t)
		f.seed(t, "boss", access.RoleSiteAdministrator, identity.ServerObject())
		f.seedFloorGroup(t, "bg-a", "bg-b", "bg-c")

		f.as(t, "boss",
			apiCall{http.MethodDelete, "/api/server/groups/grp-floor/members/prn-bg-a", "", http.StatusNoContent}, nil)

		// The accepted removal writes one audit entry with the action and the
		// object of the write, and no denial.
		accepted := floorEntries(t, f.store, identity.ActionServerManageGroups, audit.OutcomeSuccess,
			"group:grp-floor#member:prn-bg-a")
		if len(accepted) != 1 {
			t.Fatalf("accepted entries of the removal = %+v, want one", accepted)
		}

		if accepted[0].Kind != audit.KindChange || accepted[0].Namespace != audit.ServerScope {
			t.Fatalf("accepted entry = %+v, want a change of the scope @server", accepted[0])
		}

		wantNoDeniedGroupEntry(t, f, "group:grp-floor#member:prn-bg-a")
	})

	t.Run("delete a group when a direct grant keeps two", func(t *testing.T) {
		t.Parallel()

		f := newAccessFixture(t)
		f.seed(t, "boss", access.RoleSiteAdministrator, identity.ServerObject())
		f.seedFloorGroup(t, "bg-a", "bg-b")
		f.grant(t, "bg-a", access.RoleSiteAdministrator, identity.ServerObject())
		f.grant(t, "bg-b", access.RoleSiteAdministrator, identity.ServerObject())

		f.as(t, "boss", apiCall{http.MethodDelete, "/api/server/groups/grp-floor", "", http.StatusNoContent}, nil)
	})
}

// TestBreakGlassFloorGroupOtherErrors proves that a guarded group write that
// fails with an error other than the floor refusal writes exactly one entry,
// a failure entry, and no denied entry of the floor: the delete of a group
// that does not exist and the removal of the last site administrator.
func TestBreakGlassFloorGroupOtherErrors(t *testing.T) {
	t.Parallel()

	t.Run("delete a group that does not exist", func(t *testing.T) {
		t.Parallel()

		f := newAccessFixture(t)
		f.seed(t, "boss", access.RoleSiteAdministrator, identity.ServerObject())
		f.seedFloorGroup(t, "bg-a", "bg-b")

		f.as(t, "boss",
			apiCall{http.MethodDelete, "/api/server/groups/grp-missing", "", http.StatusNotFound}, nil)

		wantOneGroupFailure(t, f, "group:grp-missing")
	})

	t.Run("remove the last site administrator", func(t *testing.T) {
		t.Parallel()

		// The caller holds the site administrator role only through the
		// group, and is its only member, so the removal of the caller ends
		// the last site administrator path.
		f := newAccessFixture(t)
		f.seed(t, "boss", "", identity.Object{})
		f.seedFloorGroup(t)

		at := floorSeedTime()
		mem := principal.Membership{
			AddedAt: at, SuspendedAt: time.Time{}, GroupID: "grp-floor", PrincipalID: "prn-boss",
			Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive,
			Pinned: false,
		}
		allow := principal.MemberCheck(func(_ context.Context, _ principal.GroupReads) error { return nil })

		err := f.store.AddMember(t.Context(), mem, storetest.ServerChange(at, "group:grp-floor#member:prn-boss"),
			allow, nil)
		if err != nil {
			t.Fatalf("add member: %v", err)
		}

		cookie, csrf := f.sessionOf(t, "boss", f.sessions.Now())

		req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete,
			"/api/server/groups/grp-floor/members/prn-boss", nil)
		req.AddCookie(cookie)
		req.Header.Set(apiserver.CSRFHeader, csrf)
		req.Header.Set("Sec-Fetch-Site", "same-origin")

		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusConflict {
			t.Fatalf("status %d, want 409: %s", rec.Code, rec.Body.String())
		}

		if got := floorMemberCount(t, f); got != 1 {
			t.Fatalf("members after the refused removal = %d, want 1", got)
		}

		wantOneGroupFailure(t, f, "group:grp-floor#member:prn-boss")
	})
}

// wantOneGroupFailure fails the test unless the scope @server holds exactly
// one entry of the group management on object, with the outcome failure and
// a reason that is not the reason of the floor.
func wantOneGroupFailure(t *testing.T, f accessFixture, object string) {
	t.Helper()

	var entries []audit.Entry

	all := serverEntries(t, f.store)
	for i := range all {
		if all[i].Action == string(identity.ActionServerManageGroups) && all[i].Object == object {
			entries = append(entries, all[i])
		}
	}

	if len(entries) != 1 {
		t.Fatalf("entries of the group write on %s = %+v, want one", object, entries)
	}

	if entries[0].Outcome != audit.OutcomeFailure || entries[0].Reason == errcode.PrincipalNoWorkingBreakGlass {
		t.Fatalf("entry of the group write = %+v, want a failure that is not the floor refusal", entries[0])
	}
}

// TestBreakGlassFloorGroupHostileIDs sends hostile ids at the guarded
// removal route: a malformed id and an id with SQL text. Each id matches no
// row, answers 404, and changes no count.
func TestBreakGlassFloorGroupHostileIDs(t *testing.T) {
	t.Parallel()

	t.Run("a malformed id answers 404 and changes no count", func(t *testing.T) {
		t.Parallel()

		f := newAccessFixture(t)
		f.seed(t, "boss", access.RoleSiteAdministrator, identity.ServerObject())
		f.seedFloorGroup(t, "bg-a", "bg-b")

		for _, path := range []string{
			"/api/server/groups/grp-%2e%2e%2fetc/members/prn-bg-a",
			"/api/server/groups/grp-floor/members/prn-%2e%2e%2fetc",
			"/api/server/groups/grp-floor/members/prn-bg-a%00",
			"/api/server/groups/grp-floor/members/prn-bg-a/extra",
			"/api/server/groups/grp-floor%0d%0aInjected/members/prn-bg-a",
			"/api/server/groups/grp-floor/members/prn-bg-a%0d%0aInjected",
			"/api/server/groups/" + strings.Repeat("g", 2000) + "/members/prn-bg-a",
			"/api/server/groups/grp-floor/members/" + strings.Repeat("p", 2000),
			"/api/server/groups/grp-floor/members/prn-bg-a,prn-bg-b",
			"/api/server/groups/grp-floor/members/prn-bg-a/prn-bg-b",
		} {
			f.as(t, "boss", apiCall{http.MethodDelete, path, "", http.StatusNotFound}, nil)
		}

		if got := floorMemberCount(t, f); got != 2 {
			t.Fatalf("members after the hostile paths = %d, want 2", got)
		}

		if got := workingCountOf(t, f); got != 2 {
			t.Fatalf("working accounts after the hostile paths = %d, want 2", got)
		}
	})

	t.Run("SQL text in an id matches no row", func(t *testing.T) {
		t.Parallel()

		f := newAccessFixture(t)
		f.seed(t, "boss", access.RoleSiteAdministrator, identity.ServerObject())
		f.seedFloorGroup(t, "bg-a", "bg-b")

		f.as(t, "boss", apiCall{
			http.MethodDelete,
			"/api/server/groups/grp-floor/members/" + url.PathEscape("prn-bg-a' OR '1'='1"),
			"",
			http.StatusNotFound,
		}, nil)

		f.as(t, "boss", apiCall{
			http.MethodDelete,
			"/api/server/groups/" + url.PathEscape("grp-floor'; DROP TABLE group_members;--") + "/members/prn-bg-a",
			"",
			http.StatusNotFound,
		}, nil)

		if got := floorMemberCount(t, f); got != 2 {
			t.Fatalf("members after the hostile ids = %d, want 2", got)
		}

		if _, err := f.store.GetGroup(t.Context(), "grp-floor"); err != nil {
			t.Fatalf("get group after the hostile ids: %v, want the group to stay", err)
		}
	})
}

// TestBreakGlassFloorGroupHostileCallers sends hostile callers at the
// guarded removal route: a caller without the action, a caller with a forged
// actor header, and a store whose floor count fails. Each answer names the
// checked caller in its entry, and a failed count answers 500 with one
// failure entry that holds the object of the write.
func TestBreakGlassFloorGroupHostileCallers(t *testing.T) {
	t.Parallel()

	t.Run("a caller without the action is refused and changes no count", func(t *testing.T) {
		t.Parallel()

		f := newAccessFixture(t)
		f.seed(t, "boss", access.RoleSiteAdministrator, identity.ServerObject())
		f.seedFloorGroup(t, "bg-a", "bg-b")

		// bob holds no grant, so the route refuses the action.
		f.as(t, "bob",
			apiCall{http.MethodDelete, "/api/server/groups/grp-floor/members/prn-bg-a", "", http.StatusForbidden}, nil)

		if got := floorMemberCount(t, f); got != 2 {
			t.Fatalf("members after the refused call = %d, want 2", got)
		}

		if got := workingCountOf(t, f); got != 2 {
			t.Fatalf("working accounts after the refused call = %d, want 2", got)
		}
	})

	t.Run("a forged actor header does not name the refusal entry", func(t *testing.T) {
		t.Parallel()

		f := newAccessFixture(t)
		f.seed(t, "boss", access.RoleSiteAdministrator, identity.ServerObject())
		f.seedFloorGroup(t, "bg-a", "bg-b")

		// The actor of an entry comes from the checked session, never from a
		// header of the request.
		cookie, csrf := f.sessionOf(t, "boss", f.sessions.Now())

		const path = "/api/server/groups/grp-floor/members/prn-bg-a"

		req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, path, nil)
		req.AddCookie(cookie)
		req.Header.Set(apiserver.CSRFHeader, csrf)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Dustpan-Actor", "intruder")
		req.Header.Set("X-Forwarded-User", "intruder")

		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusConflict {
			t.Fatalf("delete with a forged actor header answers %d, want 409 (%s)", rec.Code, rec.Body.String())
		}

		refusals := floorEntries(t, f.store, identity.ActionServerManageGroups, audit.OutcomeDenied,
			"group:grp-floor#member:prn-bg-a")
		if len(refusals) != 1 {
			t.Fatalf("denied entries with a forged actor = %+v, want one", refusals)
		}

		if refusals[0].Subject != "boss" {
			t.Fatalf("denied entry subject = %q, want the checked caller boss", refusals[0].Subject)
		}
	})

	t.Run("a failed count answers 500 and one failure entry", func(t *testing.T) {
		t.Parallel()

		f := newAccessFixtureAll(t, accessFixtureParts{
			entries:  func(st *sqlite.Store) auditStore { return st },
			passkeys: nil, tweak: nil, links: noGitHostLinks,
			ports: accessPorts{collections: nil, settings: nil, authzSettings: nil},
			now:   nil, logger: nil, noSignIn: "", getGrantErr: nil, afterRevoke: nil, tokenList: nil,
			principalReadFails: "", groupCountFails: true, testPeriod: nil,
			beforeTokenWrite: nil,
		})
		f.seed(t, "boss", access.RoleSiteAdministrator, identity.ServerObject())
		f.seedFloorGroup(t, "bg-a", "bg-b")

		f.as(t, "boss", apiCall{
			http.MethodDelete, "/api/server/groups/grp-floor/members/prn-bg-a", "", http.StatusInternalServerError,
		}, nil)

		if got := floorMemberCount(t, f); got != 2 {
			t.Fatalf("members after a failed count = %d, want 2", got)
		}

		// A failed count is not a refusal of the floor: it answers 500 and
		// writes one failure entry with the object of the write.
		failed := floorEntries(t, f.store, identity.ActionServerManageGroups, audit.OutcomeFailure,
			"group:grp-floor#member:prn-bg-a")
		if len(failed) != 1 {
			t.Fatalf("failure entries after a failed count = %+v, want one with the object", failed)
		}

		wantNoDeniedGroupEntry(t, f, "group:grp-floor#member:prn-bg-a")
	})
}

// TestBreakGlassFloorGroupAuditFailure proves that the denied entry of a
// refused group write is a required write: when the audit insert fails, the
// answer is 500, no entry stays, the write does not happen, and the server
// logs the action and the object.
func TestBreakGlassFloorGroupAuditFailure(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		path   string
		object string
	}{
		{
			name: "remove a member below the floor", path: "/api/server/groups/grp-floor/members/prn-bg-a",
			object: "group:grp-floor#member:prn-bg-a",
		},
		{name: "delete a group below the floor", path: "/api/server/groups/grp-floor", object: "group:grp-floor"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var logs bytes.Buffer

			f := newAccessFixtureAll(t, accessFixtureParts{
				entries:  func(st *sqlite.Store) auditStore { return st },
				passkeys: nil, tweak: nil, links: noGitHostLinks,
				ports: accessPorts{collections: nil, settings: nil, authzSettings: nil},
				now:   nil, logger: slog.New(slog.NewTextHandler(&logs, nil)), noSignIn: "",
				getGrantErr: nil, afterRevoke: nil, tokenList: nil, principalReadFails: "",
				groupCountFails: false, testPeriod: nil,
				beforeTokenWrite: nil,
			})
			f.seed(t, "boss", access.RoleSiteAdministrator, identity.ServerObject())
			f.seedAdministratorWithProvider(t)
			f.seedFloorGroup(t, "bg-a", "bg-b")

			// The console session writes its own audit entry, so it starts
			// before the trigger breaks each insert.
			cookie, csrf := f.sessionOf(t, "boss", f.sessions.Now())
			before := groupFloorEntryCount(t, f)
			failGroupAuditInserts(t, f.path)

			f.asSessionCookie(t, cookie, csrf,
				apiCall{http.MethodDelete, tc.path, "", http.StatusInternalServerError}, nil)

			requireGroupWriteFailedClosed(t, f, before, logs.String(), tc.object)
		})
	}
}

// requireGroupWriteFailedClosed checks that a group write whose refusal entry
// failed left no entry and no change, and that the log names the action and
// the object.
func requireGroupWriteFailedClosed(t *testing.T, f accessFixture, before int, logs, object string) {
	t.Helper()

	if got := groupFloorEntryCount(t, f); got != before {
		t.Fatalf("entries after the failed refusal entry = %d, want %d", got, before)
	}

	if got := floorMemberCount(t, f); got != 2 {
		t.Fatalf("members after the failed refusal entry = %d, want 2", got)
	}

	if _, err := f.store.GetGroup(t.Context(), "grp-floor"); err != nil {
		t.Fatalf("group after the failed refusal entry: %v, want the group to stay", err)
	}

	for _, want := range []string{"action=server:manage-groups", "object=" + object} {
		if !strings.Contains(logs, want) {
			t.Fatalf("log after the failed refusal entry = %q, want %q", logs, want)
		}
	}
}

// failGroupAuditInserts makes each later insert of an audit entry fail in the
// database of the fixture. It uses a second connection to its file.
func failGroupAuditInserts(t *testing.T, path string) {
	t.Helper()

	conn, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close database: %v", closeErr)
		}
	})

	const query = `CREATE TRIGGER break_glass_group_forced_error BEFORE INSERT ON audit_entries
		BEGIN SELECT RAISE(ABORT, 'forced error'); END`

	if _, execErr := conn.ExecContext(t.Context(), query); execErr != nil {
		t.Fatalf("create the forced error trigger: %v", execErr)
	}
}

// groupFloorEntryCount returns the number of entries of the installation
// audit log.
func groupFloorEntryCount(t *testing.T, f accessFixture) int {
	t.Helper()

	listing, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the entries of the installation: %v", err)
	}

	return len(listing.Entries)
}

// floorMemberCount returns the number of current members of grp-floor.
func floorMemberCount(t *testing.T, f accessFixture) int64 {
	t.Helper()

	_, total, err := f.store.ListMembers(t.Context(), "grp-floor", principal.Query{
		After: "", Low: "", High: "", Limit: 1, InstallationOnly: false,
	})
	if err != nil {
		t.Fatalf("list members: %v", err)
	}

	return total
}

// workingCountOf returns the count of working break-glass accounts of the
// fixture store at the seed time.
func workingCountOf(t *testing.T, f accessFixture) int64 {
	t.Helper()

	n, err := f.store.CountWorkingBreakGlass(t.Context(), floorSeedTime())
	if err != nil {
		t.Fatalf("count the working accounts: %v", err)
	}

	return n
}
