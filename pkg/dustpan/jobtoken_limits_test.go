package dustpan_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestAccessLimitHoldsForAJobToken proves that the rule of job tokens and the access
// limits both decide the calls of a job token, and that the stricter answer wins: a
// call that the rule allows is refused under a limit, with a denied entry. These calls
// include the reads that a tool makes at its start, which do not use Authorize.
func TestAccessLimitHoldsForAJobToken(t *testing.T) {
	t.Parallel()

	const (
		namespaceRead = `forbid (principal, action == OpenDustpan::Action::"namespace:read", resource);`
		callerRead    = `forbid (principal, action == OpenDustpan::Action::"caller:read", resource);`
		unitRead      = `forbid (principal, action == OpenDustpan::Action::"unit:read", resource);`
	)

	for _, tc := range []struct {
		name, path, scheme string
		scope              namespace.Name
		limit              gate.Scope
		policy             string
	}{
		{
			"the entitlements", "/api/v2/organizations/acme/entitlement-set", schemeBearer, "acme",
			gate.NamespaceScope("acme"), namespaceRead,
		},
		{
			"the user, with a limit on the organization", "/api/user", schemeToken, audit.ServerScope,
			gate.NamespaceScope("acme"), namespaceRead,
		},
		{
			"the user, with a limit on the read of the caller", "/api/user", schemeToken, audit.ServerScope,
			gate.InstallationScope(), callerRead,
		},
		{
			"the default organization", "/api/user/organizations/default", schemeToken, audit.ServerScope,
			gate.NamespaceScope("acme"), namespaceRead,
		},
		{
			"the workspace of the job", "/api/v2/organizations/acme/workspaces/web", schemeBearer, "acme",
			gate.NamespaceScope("acme"), unitRead,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := setupJobTokenStateGate(t)
			req := gateReq{method: http.MethodGet, path: tc.path, body: "", scheme: tc.scheme, user: ""}

			if status, body := e.send(t, e.token, req); status != http.StatusOK {
				t.Fatalf("answer with no limit = %d %s, want 200", status, body)
			}

			denied := e.deniedIn(t, tc.scope)

			putLimit(t, e.f.store, tc.limit, tc.policy)

			status, body := e.send(t, e.token, req)
			if status != http.StatusForbidden || !strings.Contains(body, "gate.limited") {
				t.Fatalf("answer under the limit = %d %s, want 403 gate.limited", status, body)
			}

			if got := e.deniedIn(t, tc.scope); got != denied+1 {
				t.Errorf("denied entries = %d, want %d", got, denied+1)
			}
		})
	}
}
