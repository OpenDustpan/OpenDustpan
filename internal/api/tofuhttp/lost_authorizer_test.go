package tofuhttp_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/api/tofuhttp"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// errAuthorizer is a failure of the Authorizer that is not an outage.
var errAuthorizer = errors.New("authorizer failed")

// faultyAuthz fails the checks of one action with err, after the first pass
// checks of it, and allows the rest.
type faultyAuthz struct {
	userAuthz

	action identity.Action
	err    error
	pass   int64
	calls  *atomic.Int64
}

func (a faultyAuthz) Authorize(
	_ context.Context, _ identity.Principal, action identity.Action, _ identity.Object,
) error {
	if action == a.action && a.calls.Add(1) > a.pass {
		return a.err
	}

	return nil
}

// overrideFault is a request whose check of an override action fails, with the
// answer and the reason of the audit entry.
type overrideFault struct {
	name   string
	method string
	body   string
	action identity.Action
	err    error
	status int
	reason string
	// pass is the number of checks that succeed before the failure.
	pass int64
}

// overrideFaults returns the cases of TestOverrideCheckWithAFailedAuthorizer.
func overrideFaults() []overrideFault {
	lost := fmt.Errorf("read the grants: %w", namespace.ErrUnavailable)
	forced, unlocked := identity.ActionUnitWriteForced, identity.ActionUnitWriteUnlocked

	return []overrideFault{
		{"unlock, outage", "UNLOCK", "", forced, lost, http.StatusServiceUnavailable, refusal.ReasonStoreLost, 0},
		{
			"unlock, outage at the check of the override", "UNLOCK", "", forced, lost,
			http.StatusServiceUnavailable, refusal.ReasonStoreLost, 1,
		},
		{"unlock, denied", "UNLOCK", "", forced, identity.ErrDenied, http.StatusForbidden, refusal.ReasonPolicy, 0},
		{
			"unlock, unknown", "UNLOCK", "", forced, errAuthorizer,
			http.StatusInternalServerError, refusal.ReasonFailed, 0,
		},
		{
			"write, forced outage", http.MethodPost, unlockedState, forced, lost,
			http.StatusServiceUnavailable, refusal.ReasonStoreLost, 0,
		},
		{
			"write, unlocked outage", http.MethodPost, unlockedState, unlocked, lost,
			http.StatusServiceUnavailable, refusal.ReasonStoreLost, 0,
		},
	}
}

// TestOverrideCheckWithAFailedAuthorizer proves the answer of a force-unlock
// and of a state write when the check of an override action fails. An outage
// answers 503 with Retry-After. A denial of the force-unlock answers 403, and an
// unknown error 500. No case releases the lock or writes a state, and each one
// leaves one audit entry with its reason.
func TestOverrideCheckWithAFailedAuthorizer(t *testing.T) {
	t.Parallel()

	for _, tc := range overrideFaults() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			units, entries := newFakeUnits(true), newTestAudit()
			body, lock := tc.body, units.ws.Lock

			if tc.method == "UNLOCK" {
				lockedBy(lockOne, "bob")(units)
				body, lock = lockBody(lockOne, "bob"), units.ws.Lock
			}

			h, err := tofuhttp.NewHandler(tofuhttp.Config{
				AddressGate: nil, Authenticator: tokenAuth{},
				Authorizer: faultyAuthz{
					userAuthz: userAuthz{}, action: tc.action, err: tc.err, pass: tc.pass, calls: &atomic.Int64{},
				},
				Logger: slog.New(slog.DiscardHandler), Workspaces: units, Namespaces: fakeNamespaces{},
				Audit: entries, Gate: nil, OnAuditFailure: nil, DenialLimiter: nil,
				StateGuard: stategate.Off("the test keeps no gates"), Placer: testPlacer(),
			})
			if err != nil {
				t.Fatalf("new handler: %v", err)
			}

			rec := do(h, tc.method, unitPath, body, bearer(adminToken))
			outage := errors.Is(tc.err, namespace.ErrUnavailable)
			if rec.Code != tc.status || (rec.Header().Get("Retry-After") != "") != outage {
				t.Fatalf("status %d, Retry-After %q, want %d: %s",
					rec.Code, rec.Header().Get("Retry-After"), tc.status, rec.Body.String())
			}

			checkNothingChanged(t, units, lock)

			got := entries.entries
			if len(got) != 1 || got[0].Outcome != audit.OutcomeDenied || got[0].Action != string(tc.action) ||
				!strings.HasPrefix(got[0].Reason, tc.reason) {
				t.Fatalf("audit entries = %+v, want one for %s with the reason %q", got, tc.action, tc.reason)
			}
		})
	}
}

// checkNothingChanged checks that no force-unlock and no state write reached
// units, and that the lock is still lock.
func checkNothingChanged(t *testing.T, units *fakeUnits, lock workspace.Lock) {
	t.Helper()

	units.mu.Lock()
	defer units.mu.Unlock()

	if len(units.forced) != 0 || len(units.expects) != 0 || units.ws.Lock != lock {
		t.Fatalf("forced %+v, writes %v, lock %+v, want no change", units.forced, units.expects, units.ws.Lock)
	}
}
