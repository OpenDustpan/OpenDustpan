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

// TestAccessLimitOnTheLastWriteOfACanceledJob proves that a limit for other callers
// leaves the last state write and the unlock of a canceled apply job alone, and that a
// limit for this caller refuses the write and keeps the state. A resource can then be
// missing from the state: the limit is the stricter answer, and its author chose it.
func TestAccessLimitOnTheLastWriteOfACanceledJob(t *testing.T) {
	t.Parallel()

	const (
		others    = `forbid (principal, action, resource) when { context.principal.kind == "agent" };`
		jobTokens = `forbid (principal, action == OpenDustpan::Action::"unit:write", resource) ` +
			`when { context.principal.credential == "job-token" };`
	)

	for _, tc := range lockedWrites() {
		t.Run(tc.name+"/a limit for other callers", func(t *testing.T) {
			t.Parallel()

			e := setupJobTokenStateGate(t)
			e.setApplyPhase(t, "job-1")
			putLimit(t, e.f.store, gate.NamespaceScope("acme"), others)

			if status, body := e.send(t, e.token, tc.lock(e)); status != http.StatusOK {
				t.Fatalf("lock = %d %s, want 200", status, body)
			}

			checkLastWrite(t, e, tc, 0)
		})

		t.Run(tc.name+"/a limit for job tokens", func(t *testing.T) {
			t.Parallel()

			checkLimitedLastWrite(t, tc, jobTokens)
		})
	}
}

// checkLimitedLastWrite stores the limit policy while an apply job holds the lock,
// cancels the job, and checks that the limit refuses the write and that the state stays.
func checkLimitedLastWrite(t *testing.T, tc lockedWrite, policy string) {
	t.Helper()

	e := setupJobTokenStateGate(t)
	e.setApplyPhase(t, "job-1")

	if status, body := e.send(t, e.token, tc.lock(e)); status != http.StatusOK {
		t.Fatalf("lock = %d %s, want 200", status, body)
	}

	putLimit(t, e.f.store, gate.NamespaceScope("acme"), policy)

	before, denied := e.currentVersion(t), e.deniedIn(t, "acme")
	e.cancelJob(t, 0)

	status, body := e.send(t, e.token, tc.write(e))
	// The TFE API answers 404: a canceled job can no longer read its workspace.
	if status != http.StatusForbidden && status != http.StatusNotFound {
		t.Fatalf("write under the limit = %d %s, want 403 or 404", status, body)
	}

	if after := e.currentVersion(t); after != before {
		t.Errorf("current version = %s, want %s", after, before)
	}

	if got := e.deniedIn(t, "acme"); got != denied+1 {
		t.Errorf("denied entries = %d, want %d", got, denied+1)
	}

	if refusals := e.limitRefusals(t); refusals == 0 {
		t.Error("no decision record names the limit, so another rule refused the write")
	}
}

// limitRefusals returns the number of decision records of the access limits in acme.
func (e gateEnv) limitRefusals(t *testing.T) int {
	t.Helper()

	records, err := e.f.store.Records().ListByChange(
		t.Context(), "acme", gate.ChangeRef{Kind: gate.ChangeAccess, ID: ""},
	)
	if err != nil {
		t.Fatalf("query the decision records: %v", err)
	}

	return len(records)
}
