package server_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/pkg/freshstep"
)

// sendToken sends a request with an access token and no console session.
func sendToken(t *testing.T, h testHandler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-token")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

// wantNoStep fails when rec is the refusal of a missing fresh step. The other
// checks of the route (the reach of the caller, the object) may still refuse
// the request of a token whose person is not the person of the console
// session. Those refusals are not the subject of this table.
func wantNoStep(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()

	if rec.Code == http.StatusForbidden && strings.Contains(rec.Body.String(), freshErrorCode) {
		t.Errorf("with the setting off the request asked for a step: %d %s", rec.Code, rec.Body.String())
	}

	if rec.Code >= http.StatusInternalServerError {
		t.Errorf("with the setting off the request = %d %s, want no server error", rec.Code, rec.Body.String())
	}
}

// TestFreshStepPolicyGatesEachHandlerSite proves for each handler site of the
// installation API that asks for a fresh step (the token routes, the token
// policy, the session policy, the providers, the gate configuration, the
// access routes, the IP allowlists, the audit chain, and the Git host writes):
// with the setting freshAuthEnabled off, an access token with no console
// session passes with no step, and with the setting on, the same request gets
// 403 mfa.fresh-step-required. The off rows fail when a site stops asking the
// policy, because that site then answers 403. The on rows fail when a site
// stops asking for the step.
func TestFreshStepPolicyGatesEachHandlerSite(t *testing.T) {
	t.Parallel()

	for _, route := range freshRoutes() {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()

			e := newProviderEnv(t)

			body, path := route.body, route.path
			if route.name == "create provider" {
				body = e.betaBody()
			}

			if route.setup != nil {
				if setPath := route.setup(t, e); setPath != "" {
					path = setPath
				}
			}

			e.freshOn.Store(true)
			checkTokenRefused(t, e.handler, route.method, path, body)

			e.freshOn.Store(false)
			wantNoStep(t, sendToken(t, e.handler, route.method, path, body))
		})
	}
}

// TestFactorRoutesIgnoreFreshPolicy proves that the change and the reset of a
// factor keep their fresh step with the setting freshAuthEnabled off: a
// console session whose sign-in is 48 hours old (a stolen cookie, an unlocked
// browser) gets 403 mfa.fresh-step-required on the begin, the finish and the
// removal of a passkey and on the reset of a local user. Each row fails when
// a route asks the policy again.
func TestFactorRoutesIgnoreFreshPolicy(t *testing.T) {
	t.Parallel()

	off := freshstep.PolicyFunc(func(context.Context) bool { return false })

	finish := func(*testing.T, accessFixture) string { return `{"name":"laptop","response":{}}` }
	reset := func(t *testing.T, f accessFixture) string {
		t.Helper()

		return `{"principal":"` + createRouteLocalUser(t, f) + `","reason":"lost the password"}`
	}

	tests := []struct {
		name    string
		subject string
		method  string
		target  string
		body    func(t *testing.T, f accessFixture) string
	}{
		{"passkey begin", "alice", http.MethodPost, beginTarget, nil},
		{"passkey finish", "alice", http.MethodPost, finishTarget, finish},
		{"passkey removal", "alice", http.MethodDelete, ownKeysTarget + "/pky-of-alice", nil},
		{"local user reset", "admin", http.MethodPost, "/api/dustpan/v1/local-users/reset", reset},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newAccessFixture(t)
			f.handler.SetFreshPolicy(off)
			f.seedSessionAdmin(t, tc.subject)

			body := ""
			if tc.body != nil {
				body = tc.body(t, f)
			}

			cookie, csrf := f.sessionOf(t, tc.subject, f.sessions.Now().Add(-48*time.Hour))

			req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.target, strings.NewReader(body))
			req.AddCookie(cookie)
			req.Header.Set(apiserver.CSRFHeader, csrf)
			req.Header.Set("Sec-Fetch-Site", "same-origin")

			rec := httptest.NewRecorder()
			f.handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), freshErrorCode) {
				t.Fatalf("stale session with the setting off = %d %s, want 403 %s", rec.Code, rec.Body, freshErrorCode)
			}
		})
	}
}

// TestFreshStepPolicyGatesGitHostSites is the table of the Git host writes of
// TestFreshStepPolicyGatesEachHandlerSite.
func TestFreshStepPolicyGatesGitHostSites(t *testing.T) {
	t.Parallel()

	for _, route := range hostFreshRoutes() {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()

			e := newHostEnv(t, hostAllowAll())

			if route.setup != nil {
				route.setup(t, e)
			}

			e.freshOn.Store(true)
			checkTokenRefused(t, e.handler, route.method, route.target, route.body)

			e.freshOn.Store(false)
			wantNoStep(t, sendToken(t, e.handler, route.method, route.target, route.body))
		})
	}
}
