package server_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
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
