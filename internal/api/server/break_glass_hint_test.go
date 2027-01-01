package server_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
)

// wantGrantHint fails unless rec is a 403 that names the grant to revoke first.
func wantGrantHint(t *testing.T, rec *httptest.ResponseRecorder, grant string) {
	t.Helper()

	want := `revoke the grant \"` + grant + `\", which gives namespace:break-gate-error on \"acme\" first`
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), want) {
		t.Errorf("the answer = %d %s, want 403 with %q", rec.Code, rec.Body, want)
	}
}

// TestReachRefusalsNameTheBreakGlassGrant proves that each route that compares
// reaches tells a site administrator which grant to revoke first, and that the
// request passes after the revoke.
func TestReachRefusalsNameTheBreakGlassGrant(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, path, body string }{
		{
			name: "a grant on a service principal", path: "/api/server/principals/prn-svc/grants",
			body: `{"subject":"principal:prn-ben","role":"token-manager"}`,
		},
		{
			name: "a token of a service principal", path: "/api/server/principals/prn-svc/tokens",
			body: `{"name":"ci"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newAccessFixture(t)
			f.seed(t, "sam", access.RoleSiteAdministrator, identity.ServerObject())
			f.seed(t, "ben", "", identity.Object{})
			f.seedService(t, "svc")
			f.grant(t, "svc", access.RoleGateBreaker, identity.NamespaceObject("acme"))

			wantGrantHint(t, f.postWithSessionOf(t, "sam", tc.path, tc.body), "grt-seed-svc")

			f.asFresh(t, "sam", apiCall{
				http.MethodDelete, "/api/server/namespaces/acme/grants/grt-seed-svc", "", http.StatusNoContent,
			}, nil)

			if rec := f.postWithSessionOf(t, "sam", tc.path, tc.body); rec.Code != http.StatusCreated {
				t.Errorf("after the revoke = %d %s, want 201", rec.Code, rec.Body)
			}
		})
	}
}

// TestGroupRefusalsNameTheBreakGlassGrant proves the same for a group whose
// members can act as a holder of the break-glass: a new member and the trust of
// the group are both refused, so the identity provider cannot add a member who
// then has the pass with no grant.
func TestGroupRefusalsNameTheBreakGlassGrant(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	f.seed(t, "sam", access.RoleSiteAdministrator, identity.ServerObject())
	f.seed(t, "ben", "", identity.Object{})
	f.seedService(t, "svc")

	group := f.trustGroup(t)
	f.asFresh(t, "admin", apiCall{
		http.MethodPost, "/api/server/principals/prn-svc/grants",
		`{"subject":"group:` + group + `#member","role":"token-manager"}`, http.StatusCreated,
	}, nil)

	// The service principal gets the pass after the group can act as it.
	f.grant(t, "svc", access.RoleGateBreaker, identity.NamespaceObject("acme"))

	wantGrantHint(t, f.postWithSessionOf(t, "sam", "/api/server/groups/"+group+"/members",
		`{"principalID":"prn-ben"}`), "grt-seed-svc")

	rec := f.trustRequest(t, trustCall{
		subject: "sam", method: http.MethodPut, path: trustPath(group), body: "", age: 0,
	})
	wantGrantHint(t, rec, "grt-seed-svc")
}

// TestRotateNamesTheBreakGlassGrant proves the same for the passkey of a
// break-glass account that holds the break-glass of a gate in error.
func TestRotateNamesTheBreakGlassGrant(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	f.seedSessionAdmin(t, "admin")
	account := addBreakGlassAccount(t, f)
	grantInstallation(t, f, account.ID, access.RoleInstallationGateBreaker, "grt-bg-pass")
	f.seed(t, "sam", access.RoleSiteAdministrator, identity.ServerObject())

	body := breakGlassBody(t, map[string]any{"oldPasskey": account.Passkeys[0].ID, "name": "next-key"})
	rec := f.freshPasskeyClient(t, "sam").do(http.MethodPost, breakGlassPath+"/"+account.ID+"/rotate", body)

	got := decodeErrorBody(t, rec)
	if rec.Code != http.StatusForbidden || got.ErrorCode != errcode.LocalUserOutsideReach ||
		!strings.Contains(rec.Body.String(), `revoke the grant \"grt-bg-pass\"`) {
		t.Fatalf("rotation = %d %s, want 403 with the grant to revoke", rec.Code, rec.Body)
	}
}

// TestTokenRefusalNamesNoUnreadableGrant proves that the refusal of a token
// names no grant on a namespace that the caller cannot read.
func TestTokenRefusalNamesNoUnreadableGrant(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	f.seed(t, "sam", "", identity.Object{})
	f.seedService(t, "svc")
	f.grant(t, "svc", access.RoleGateBreaker, identity.NamespaceObject("acme"))

	var role roleDoc
	f.as(t, "admin", apiCall{
		http.MethodPost, "/api/server/roles",
		`{"name":"blind-giver","actions":["installation:grant-gate-breaker","namespace:manage-access",` +
			`"principal:manage-tokens"]}`, http.StatusCreated,
	}, &role)
	f.grant(t, "sam", role.ID, identity.ServerObject())

	rec := f.postWithSessionOf(t, "sam", "/api/server/principals/prn-svc/tokens", `{"name":"ci"}`)
	if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "acme") ||
		strings.Contains(rec.Body.String(), "revoke") {
		t.Errorf("the answer = %d %s, want 403 with no namespace and no grant", rec.Code, rec.Body)
	}
}
