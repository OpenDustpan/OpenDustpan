package server_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestProtectedMemberTokenIssue(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t)
	f.seedService(t, "ci")
	var group groupDoc
	f.as(t, "admin", apiCall{http.MethodPost, "/api/server/groups", `{"name":"operators"}`, http.StatusCreated}, &group)
	f.as(
		t,
		"admin",
		apiCall{
			http.MethodPost,
			"/api/server/groups/" + group.ID + "/members",
			`{"principalID":"prn-ci"}`,
			http.StatusCreated,
		},
		nil,
	)
	f.as(
		t,
		"admin",
		apiCall{
			http.MethodPost,
			"/api/server/grants",
			`{"subject":"group:` + group.ID + `#member","role":"installation-operator"}`,
			http.StatusCreated,
		},
		nil,
	)
	const path = "/api/server/principals/prn-ci/tokens"
	const body = `{"name":"ci"}`
	before := f.countStoredTokens(t)
	rec := f.postWithSessionOf(t, "ann", path, body)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	got := decodeErrorBody(t, rec)
	if got.ErrorCode != errcode.TokenReachExceeded || !strings.Contains(got.Message, "server:backup") ||
		!strings.Contains(got.Message, group.ID) || !strings.Contains(got.Message, "prn-ci") {
		t.Fatal("missing token reach code, target or action")
	}
	if f.countStoredTokens(t) != before {
		t.Fatal("the refusal stored a token")
	}
	auditEntryOf(t, f, "ann", identity.ActionPrincipalManageTokens, audit.OutcomeFailure)
	f.seedReachGrant(t, "grt-cover", "ann", access.RoleInstallationOperator, identity.ServerObject())
	rec = f.postWithSessionOf(t, "ann", path, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status after cover = %d, want 201", rec.Code)
	}
}

func TestProtectedMemberTokenBoundary(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path string
		want       int
	}{
		{"invalid recipient", "/api/server/principals/bad%20id/tokens", http.StatusBadRequest},
		{"no token grant", "/api/server/principals/prn-ci/tokens", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAccessFixture(t)
			f.seedService(t, "ci")
			f.seed(t, "reader", access.RoleViewer, identity.ServerObject())
			before := f.countStoredTokens(t)
			rec := f.postWithSessionOf(t, "reader", tc.path, `{"name":"ci"}`)
			if rec.Code != tc.want || f.countStoredTokens(t) != before {
				t.Fatalf("status = %d, want %d and no write", rec.Code, tc.want)
			}
		})
	}
}

// tokenFailureEntries returns the failure entries of principal:manage-tokens of
// subject in the audit log of the installation.
func tokenFailureEntries(t *testing.T, f accessFixture, subject string) []audit.Entry {
	t.Helper()

	listing, err := f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	var out []audit.Entry

	for i := range listing.Entries {
		e := listing.Entries[i]
		if e.Subject == subject && e.Action == string(identity.ActionPrincipalManageTokens) &&
			e.Outcome == audit.OutcomeFailure {
			out = append(out, e)
		}
	}

	return out
}

// protectedGroupOf makes the group "operators" with installation-operator on
// the installation and returns its ID. A non-empty member joins it.
func protectedGroupOf(t *testing.T, f accessFixture, member string) string {
	t.Helper()

	var group groupDoc
	f.as(t, "admin", apiCall{http.MethodPost, "/api/server/groups", `{"name":"operators"}`, http.StatusCreated}, &group)
	f.as(t, "admin", apiCall{
		http.MethodPost, "/api/server/grants",
		`{"subject":"group:` + group.ID + `#member","role":"installation-operator"}`, http.StatusCreated,
	}, nil)

	if member != "" {
		f.as(t, "admin", apiCall{
			http.MethodPost, "/api/server/groups/" + group.ID + "/members",
			`{"principalID":"` + member + `"}`, http.StatusCreated,
		}, nil)
	}

	return group.ID
}

// checkProtectedRefusal checks a 403 answer that names the group, the
// recipient and the missing operator action.
func checkProtectedRefusal(t *testing.T, rec *httptest.ResponseRecorder, groupID, recipient string) {
	t.Helper()

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (%s)", rec.Code, rec.Body.String())
	}

	got := decodeErrorBody(t, rec)
	if got.ErrorCode != errcode.TokenReachExceeded || !strings.Contains(got.Message, "server:backup") ||
		!strings.Contains(got.Message, groupID) || !strings.Contains(got.Message, recipient) {
		t.Fatalf("refusal = %+v, want the token reach code, the group, the recipient and the action", got)
	}
}

// TestProtectedMemberTokenHolderOnPrincipal proves that a holder of
// principal:manage-tokens on the principal alone can neither make nor
// rotate a token of a principal in a protected group. Each refusal writes
// one failure entry, and no token changes.
func TestProtectedMemberTokenHolderOnPrincipal(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	f.seedService(t, "ci")
	f.seed(t, "holder", access.RoleTokenManager, identity.PrincipalObject("prn-ci"))

	var old tokenDoc
	f.as(t, "admin", apiCall{
		http.MethodPost, "/api/server/principals/prn-ci/tokens", `{"name":"old"}`, http.StatusCreated,
	}, &old)

	groupID := protectedGroupOf(t, f, "prn-ci")
	before := f.countStoredTokens(t)

	rec := f.postWithSessionOf(t, "holder", "/api/server/principals/prn-ci/tokens", `{"name":"ci"}`)
	checkProtectedRefusal(t, rec, groupID, "prn-ci")

	if got := tokenFailureEntries(t, f, "holder"); len(got) != 1 || !strings.Contains(got[0].Reason, "server:backup") {
		t.Fatalf("failure entries after the create = %+v, want one that names server:backup", got)
	}

	rec = f.postWithSessionOf(t, "holder", "/api/server/service-tokens/"+old.ID+"/rotate", `{}`)
	checkProtectedRefusal(t, rec, groupID, "prn-ci")

	if got := tokenFailureEntries(t, f, "holder"); len(got) != 2 || !strings.Contains(got[1].Reason, "server:backup") {
		t.Fatalf("failure entries after the rotation = %+v, want two that name server:backup", got)
	}

	if f.countStoredTokens(t) != before {
		t.Fatal("a refusal stored a token")
	}

	stored, err := f.store.GetToken(t.Context(), old.ID)
	if err != nil || !stored.RevokedAt.IsZero() || stored.ReplacedBy != "" {
		t.Fatalf("old token = %+v, %v, want it unchanged", stored, err)
	}
}

// lateJoin adds its target to its group once, before the next token write
// reaches the store, after every check before the write.
type lateJoin struct {
	store  atomic.Pointer[sqlite.Store]
	group  atomic.Pointer[string]
	target atomic.Pointer[string]
	err    atomic.Pointer[error]
}

func (l *lateJoin) join() {
	st, id, member := l.store.Load(), l.group.Load(), l.target.Swap(nil)
	if st == nil || id == nil || member == nil {
		return
	}

	at := time.Date(2026, time.October, 13, 12, 0, 0, 0, time.UTC)
	mem := principal.Membership{
		AddedAt: at, SuspendedAt: time.Time{}, GroupID: *id, PrincipalID: *member,
		Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive, Pinned: false,
	}
	allow := principal.MemberCheck(func(context.Context, principal.GroupReads) error { return nil })
	change := storetest.ServerChange(at, "group:"+*id)

	if err := st.AddMember(context.Background(), mem, change, allow, nil); err != nil {
		l.err.Store(&err)
	}
}

// TestProtectedMemberTokenRefusedInTheWrite adds the membership after every
// check before the write: only the check in the write transaction refuses
// the create and the rotation. Each refusal is audited and changes nothing.
func TestProtectedMemberTokenRefusedInTheWrite(t *testing.T) {
	t.Parallel()

	var late lateJoin

	f := newAccessFixtureAll(t, accessFixtureParts{
		entries: func(st *sqlite.Store) auditStore { return st }, passkeys: nil, tweak: nil,
		links: noGitHostLinks, ports: accessPorts{collections: nil, settings: nil, authzSettings: nil},
		now: nil, logger: nil, noSignIn: false, getGrantErr: nil, afterRevoke: nil, tokenList: nil,
		principalReadFails: "", groupCountFails: false, testPeriod: nil, beforeTokenWrite: late.join,
	})
	late.store.Store(f.store)

	f.seedService(t, "ci")
	f.seedService(t, "deploy")
	f.seed(t, "holder", access.RoleTokenManager, identity.PrincipalObject("prn-ci"))
	// A second holder rotates: the first one can act as prn-ci, which is a
	// member after the create, and that path is an independent cover.
	f.seed(t, "rotator", access.RoleTokenManager, identity.PrincipalObject("prn-deploy"))

	var old tokenDoc
	f.as(t, "admin", apiCall{
		http.MethodPost, "/api/server/principals/prn-deploy/tokens", `{"name":"old"}`, http.StatusCreated,
	}, &old)

	groupID := protectedGroupOf(t, f, "")
	late.group.Store(&groupID)

	before := f.countStoredTokens(t)

	member := "prn-ci"
	late.target.Store(&member)

	rec := f.postWithSessionOf(t, "holder", "/api/server/principals/prn-ci/tokens", `{"name":"ci"}`)
	checkProtectedRefusal(t, rec, groupID, "prn-ci")

	if late.target.Load() != nil {
		t.Fatal("the create did not reach the write")
	}

	member = "prn-deploy"
	late.target.Store(&member)

	rec = f.postWithSessionOf(t, "rotator", "/api/server/service-tokens/"+old.ID+"/rotate", `{}`)
	checkProtectedRefusal(t, rec, groupID, "prn-deploy")

	if late.target.Load() != nil {
		t.Fatal("the rotation did not reach the write")
	}

	if joinErr := late.err.Load(); joinErr != nil {
		t.Fatalf("add member: %v", *joinErr)
	}

	for _, subject := range []string{"holder", "rotator"} {
		if got := tokenFailureEntries(t, f, subject); len(got) != 1 {
			t.Fatalf("failure entries of %s = %+v, want one", subject, got)
		}
	}

	if f.countStoredTokens(t) != before {
		t.Fatal("a refusal stored a token")
	}

	stored, err := f.store.GetToken(t.Context(), old.ID)
	if err != nil || !stored.RevokedAt.IsZero() || stored.ReplacedBy != "" {
		t.Fatalf("old token = %+v, %v, want it unchanged", stored, err)
	}
}
