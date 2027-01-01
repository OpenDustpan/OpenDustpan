package dustpan_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// putLimit stores an access limit of scope with policy.
func putLimit(t *testing.T, st *sqlite.Store, scope gate.Scope, policy string) {
	t.Helper()

	at := time.Unix(0, 0)
	limit := gate.AccessLimit{Scope: scope, ID: "held", Version: 0, Policy: policy}

	var fence namespace.Fence

	entry := storetest.ServerChange(at, "limit:held")
	if scope.Namespace() != "" {
		fence, entry = storetest.GrantWrite(t, st, identity.NamespaceObject(scope.Namespace()), at, "limit:held")
	}

	if _, err := st.AccessLimits().Put(t.Context(), limit, 0, fence, entry); err != nil {
		t.Fatalf("put the limit: %v", err)
	}
}

// grantRole gives role on obj to the principal prn-<name>.
func grantRole(t *testing.T, st *sqlite.Store, name, role string, obj identity.Object) {
	t.Helper()

	at := time.Unix(0, 0)
	fence, entry := storetest.GrantWrite(t, st, obj, at, "grant:test")

	err := st.CreateGrant(t.Context(), access.Grant{
		ExpiresAt: nil,
		CreatedAt: at,
		Condition: nil,
		Object:    obj,
		ID:        strings.TrimSuffix("grt-more-"+name+"-"+obj.Namespace().String(), "-"),
		Role:      role,
		CreatedBy: "admin",
		Subject:   access.Subject{Kind: access.SubjectPrincipal, ID: "prn-" + name},
	}, fence, entry, nil)
	if err != nil {
		t.Fatalf("grant %s to %s: %v", role, name, err)
	}
}

// TestAccessLimitHoldsForTheNamespaceDiscovery proves that a grant inside a
// namespace does not lift a limit on the read of the namespace, on both tools,
// also for a caller who holds no grant on the namespace itself.
func TestAccessLimitHoldsForTheNamespaceDiscovery(t *testing.T) {
	t.Parallel()

	const (
		discovery = "/api/v2/organizations/acme/entitlement-set"
		policy    = `forbid (principal, action == OpenDustpan::Action::"namespace:read", resource);`
	)

	for name, onNamespace := range map[string]bool{"a grant on the collection": false, "a grant on both": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			srv, st := discoveryServer(t, access.RoleViewer)
			if onNamespace {
				grantRole(t, st, "alice", access.RoleViewer, identity.NamespaceObject("acme"))
			}

			code, body := discoveryTFEGet(t, srv, discoveryAliceToken, discovery)
			if orgs := pulumiUser(t, srv.Handler()); code != http.StatusOK || !strings.Contains(orgs, `"acme"`) {
				t.Fatalf("with no limit: discovery = %d %s, organizations = %s, want 200 and acme", code, body, orgs)
			}

			putLimit(t, st, gate.NamespaceScope("acme"), policy)

			code, body = discoveryTFEGet(t, srv, discoveryAliceToken, discovery)
			if code != http.StatusForbidden || !strings.Contains(body, "gate.limited") {
				t.Errorf("discovery under the limit = %d, want 403 gate.limited: %s", code, body)
			}

			if body := pulumiUser(t, srv.Handler()); strings.Contains(body, `"acme"`) {
				t.Errorf("the organizations under the limit are %s, want none", body)
			}
		})
	}
}

// pulumiUser returns the answer of GET /api/user for alice.
func pulumiUser(t *testing.T, handler http.Handler) string {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/user", http.NoBody)
	req.Header.Set("Authorization", "token "+discoveryAliceToken)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/user = %d: %s", rec.Code, rec.Body.String())
	}

	return rec.Body.String()
}

// TestLimitedSiteAdministratorCannotLiftTheLimit proves that a site
// administrator whom a limit holds back cannot leave the group that the limit
// names, and that a site administrator whom no limit holds back can end that
// membership.
func TestLimitedSiteAdministratorCannotLiftTheLimit(t *testing.T) {
	t.Parallel()

	srv, st := discoveryServer(t, "")
	at := time.Unix(0, 0)

	for _, name := range []string{"alice", "bob"} {
		grantRole(t, st, name, access.RoleSiteAdministrator, identity.ServerObject())
	}

	var held principal.Group

	held.CreatedAt, held.UpdatedAt, held.ID, held.Name, held.Source = at, at, "grp-held", "held", principal.SourceLocal
	if err := st.CreateGroup(t.Context(), held, storetest.ServerChange(at, "group:grp-held")); err != nil {
		t.Fatalf("create the group: %v", err)
	}

	member := principal.Membership{
		AddedAt: at, SuspendedAt: time.Time{}, GroupID: held.ID, PrincipalID: "prn-alice",
		Source: principal.MembershipSourceLocal, SourceID: "", State: principal.MembershipStateActive, Pinned: false,
	}
	allow := func(context.Context, principal.GroupReads) error { return nil }

	if err := st.AddMember(t.Context(), member, storetest.ServerChange(at, "group:grp-held"), allow, nil); err != nil {
		t.Fatalf("add alice to the group: %v", err)
	}

	putLimit(t, st, gate.InstallationScope(), `forbid (principal in OpenDustpan::Group::"grp-held", action, resource)
unless { action == OpenDustpan::Action::"server:manage-groups" };`)

	handler := startedHandler(t, srv)

	leave := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(
			t.Context(), http.MethodDelete, "/api/server/groups/grp-held/members/prn-alice", http.NoBody,
		)
		req.Header.Set("Authorization", "Bearer "+token)

		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		return rec
	}

	if rec := leave(discoveryAliceToken); rec.Code != http.StatusForbidden {
		t.Fatalf("the limited administrator leaves the group: %d, want 403: %s", rec.Code, rec.Body.String())
	}

	if rec := leave(discoveryBobToken); rec.Code != http.StatusNoContent {
		t.Fatalf("another administrator ends the membership: %d, want 204: %s", rec.Code, rec.Body.String())
	}
}
