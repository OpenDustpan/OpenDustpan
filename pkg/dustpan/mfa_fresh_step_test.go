package dustpan_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/totp"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const freshStepCode = "mfa.fresh-step-required"

// stepRoute is a route that needs a fresh step.
type stepRoute struct {
	name, path, body string
	// limited is true for a route whose refusal entry goes through the denial
	// limiter: one entry for each caller in a window.
	limited bool
}

// sensitiveState is an OpenTofu state with one sensitive attribute.
const sensitiveState = `{"version":4,"terraform_version":"1.11.0","serial":1,"lineage":"l1","outputs":{},` +
	`"resources":[{"mode":"managed","type":"terraform_data","name":"x",` +
	`"provider":"provider[\"terraform.io/builtin/terraform\"]","instances":[{"schema_version":0,` +
	`"attributes":{"token":"made-up-value"},` +
	`"sensitive_attributes":[[{"type":"get_attr","value":"token"}]]}]}]}`

// seedReveal makes a workspace with a sensitive attribute and a stack, makes alice
// an administrator of their namespace, and returns the routes of the test.
func (s mfaServer) seedReveal(t *testing.T) []stepRoute {
	t.Helper()

	admin := func(method, path, body string, want int) []byte {
		req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")

		switch {
		case strings.HasPrefix(path, "/tofu/"):
			req.SetBasicAuth("tester", adminToken)
		case strings.HasPrefix(path, "/api/stacks/"):
			req.Header.Set("Authorization", "token "+adminToken)
		default:
			req.Header.Set("Authorization", "Bearer "+adminToken)
		}

		rec := httptest.NewRecorder()
		s.handler.ServeHTTP(rec, req)

		if rec.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, rec.Code, want, rec.Body)
		}

		return rec.Body.Bytes()
	}

	const state = "/tofu/state/acme/app"

	admin(http.MethodPost, "/api/server/namespaces", `{"name":"acme"}`, http.StatusCreated)
	admin(http.MethodPost, "/api/server/namespaces/acme/grants",
		`{"subject":"principal:`+s.person+`","role":"admin"}`, http.StatusCreated)
	admin("LOCK", state, `{"ID":"seed"}`, http.StatusOK)
	admin(http.MethodPost, state+"?ID=seed", sensitiveState, http.StatusOK)
	admin("UNLOCK", state, `{"ID":"seed"}`, http.StatusOK)
	admin(http.MethodPost, "/api/stacks/acme/web", `{"stackName":"prod"}`, http.StatusOK)

	id := func(path string) string {
		type resource struct {
			ID string `json:"id"`
		}

		var doc struct {
			Data resource `json:"data"`
		}

		err := json.Unmarshal(admin(http.MethodGet, path, "", http.StatusOK), &doc)
		if err != nil || doc.Data.ID == "" {
			t.Fatalf("GET %s: no data.id (%v)", path, err)
		}

		return doc.Data.ID
	}

	version := id("/api/v2/workspaces/" + id("/api/v2/organizations/acme/workspaces/app") + "/current-state-version")

	return []stepRoute{
		{name: "token", path: "/api/dustpan/v1/me/tokens", body: `{"name":"laptop"}`, limited: false},
		{
			name: "trust rule", path: "/api/dustpan/v1/namespaces/acme/trust-rules",
			body: `{"name":"ci","issuer":"https://issuer.example.com","audience":"dustpan","keySource":"discovery",` +
				`"principal":"` + s.person + `","conditions":[{"claim":"sub","values":["x"]}]}`,
			limited: false,
		},
		{
			name: "trust bundle", path: "/api/dustpan/v1/namespaces/acme/trust-bundles",
			body: `{"pem":"no certificate"}`, limited: true,
		},
		{
			name:    "TFE reveal",
			path:    "/api/v2/state-versions/" + version + "/actions/reveal",
			body:    `{"data":{"type":"state-version-reveals","attributes":{"path":"/resources/0/instances/0/attributes/token"}}}`,
			limited: false,
		},
		{
			name: "Pulumi reveal", path: "/api/stacks/acme/web/prod/state/latest/reveal",
			body: `{"path":"outputs.password"}`, limited: false,
		},
	}
}

// cookieOf returns the value of the cookie name of rec, or "".
func cookieOf(rec *httptest.ResponseRecorder, name string) string {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c.Value
		}
	}

	return ""
}

// step sends the request of route with the session cookie and the access cookie
// that the sign-in signIn set.
func (s mfaServer) step(t *testing.T, signIn *httptest.ResponseRecorder, route stepRoute) *httptest.ResponseRecorder {
	t.Helper()

	cookie := sessionOf(t, signIn)

	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, route.path, strings.NewReader(route.body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", localPublicURL)
	r.Header.Set("X-Dustpan-Csrf", s.readSession(t, cookie).csrf)
	r.Header.Set("Cookie", sessionauth.Cookie+"="+cookie+"; "+
		sessionauth.AccessCookie+"="+cookieOf(signIn, sessionauth.AccessCookie))

	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, r)

	return rec
}

// wantStep fails unless each route takes the step of signIn. A route that takes
// it can still refuse the request for another reason, for example a stack with
// no state.
func (s mfaServer) wantStep(t *testing.T, what string, signIn *httptest.ResponseRecorder, routes []stepRoute) {
	t.Helper()

	for _, route := range routes {
		rec := s.step(t, signIn, route)

		// The person may not act as itself in a trust rule. That check comes
		// after the step.
		later := strings.Contains(rec.Body.String(), "principal:manage-tokens")
		if rec.Code == http.StatusUnauthorized || (rec.Code == http.StatusForbidden && !later) {
			t.Errorf("%s: %s = %d, want the step to pass: %s", what, route.name, rec.Code, rec.Body)
		}

		// The TFE row reveals the value, so its absence in a refusal has a meaning.
		if route.name == "TFE reveal" && !strings.Contains(rec.Body.String(), "made-up-value") {
			t.Errorf("%s: %s = %d with no value: %s", what, route.name, rec.Code, rec.Body)
		}
	}
}

// refusals counts the entries of a refused or failed request in the audit logs of
// the server and of the namespace acme.
func (s mfaServer) refusals(t *testing.T) int {
	t.Helper()

	n := 0

	for _, scope := range []namespace.Name{audit.ServerScope, "acme"} {
		listing, err := s.st.List(t.Context(), scope, audit.Page{Size: audit.MaxPageSize, Before: 0})
		if err != nil {
			t.Fatalf("audit entries of %q: %v", scope, err)
		}

		for i := range listing.Entries {
			if listing.Entries[i].Outcome != audit.OutcomeSuccess {
				n++
			}
		}
	}

	return n
}

// wantNoStep fails unless each route refuses the step of signIn with 403, the
// error code and the path of a new sign-in, and writes one entry of the refusal.
// A limited route writes fewest entries or more: 0 when the routes refused the
// same caller before.
func (s mfaServer) wantNoStep(
	t *testing.T, what string, fewest int, signIn *httptest.ResponseRecorder, routes []stepRoute,
) {
	t.Helper()

	for _, route := range routes {
		before := s.refusals(t)
		rec := s.step(t, signIn, route)
		body := rec.Body.String()

		if got := s.refusals(t) - before; got != 1 && (!route.limited || got != fewest) {
			t.Errorf("%s: %s wrote %d entries of the refusal, want 1", what, route.name, got)
		}

		if rec.Code != http.StatusForbidden || !strings.Contains(body, freshStepCode) {
			t.Errorf("%s: %s = %d, want 403 %s: %s", what, route.name, rec.Code, freshStepCode, body)
		}

		if !strings.Contains(body, sessionauth.LocalSignInPath) || strings.Contains(body, "made-up-value") {
			t.Errorf("%s: %s: no path of a new sign-in, or the secret value: %s", what, route.name, body)
		}
	}
}

// TestMfaFreshStepForTokenAndReveal checks token creation and the reveal of a
// secret on both tool APIs. While built-in MFA is on, only a new second factor
// gives a person with a factor the step.
func TestMfaFreshStepForTokenAndReveal(t *testing.T) {
	t.Parallel()

	var ahead atomic.Int64

	s := newMFAServer(t, dustpan.WithClock(func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }))
	routes := s.seedReveal(t)
	reveals := routes[1:]

	// A window under the life of the access cookie, so that the window decides and
	// not the end of the cookie.
	policy := s.do(t, http.MethodPatch, "/api/server/session-policy", `{"freshAuthSeconds":60}`, administrator())
	wantAnswer(t, "window", policy, http.StatusOK, "")
	s.set(t, `{"freshAuthEnabled":true}`)

	key := s.enroll(t)
	password := s.password(t)
	wantAnswer(t, "password, MFA off", password, http.StatusNoContent, "")

	// While built-in MFA is off, the age of the sign-in decides on a reveal.
	s.wantStep(t, "MFA off, a new sign-in", password, reveals)

	// The session of the password stays when built-in MFA goes on, but it gives
	// no step.
	s.set(t, `{"mfa.enabled":true}`)
	s.wantNoStep(t, "a password only", 1, password, routes)

	recovery := s.factor(t, s.pending(t, "recovery"), recoveryBody("recovery-a"), nil)
	wantAnswer(t, "recovery code", recovery, http.StatusNoContent, "")
	s.wantNoStep(t, "a recovery code", 0, recovery, routes)

	code := totp.Code(key, totp.StepOf(time.Now()))
	factor := s.factor(t, s.pending(t, "TOTP"), totpBody(code), nil)
	wantAnswer(t, "TOTP", factor, http.StatusNoContent, "")
	s.wantStep(t, "a new second factor", factor, routes)

	ahead.Store(int64(2 * time.Minute))
	s.wantNoStep(t, "an old second factor", 0, factor, routes)
}
