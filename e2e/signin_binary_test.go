//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/oauth/oauthtest"
	"opendustpan.org/opendustpan/internal/proxytest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
)

// refusalWant names one refused sign-in in the audit log.
type refusalWant struct {
	provider string
	reason   string
	kind     string
}

// entries returns the audit entries of the refused sign-in want in env.
func (want refusalWant) entries(t *testing.T, env *e2e.Env) []auditListItem {
	t.Helper()

	entries := readAuditEntries(t.Context(), t, env, "@server")

	out := make([]auditListItem, 0)

	for i := range entries {
		e := &entries[i]
		if e.Action == string(session.ActionSignIn) && e.Outcome == string(audit.OutcomeFailure) &&
			e.Object == "sign-in-provider:"+want.provider && auditReasonOf(e) == want.reason &&
			auditChangeOf(e, "provider") == want.provider && auditChangeOf(e, "method") == want.kind {
			out = append(out, *e)
		}
	}

	return out
}

// checkOneMoreRefusal fails unless the entry count of want grew by one after
// the refused request.
func checkOneMoreRefusal(t *testing.T, env *e2e.Env, want refusalWant, before int) {
	t.Helper()

	got := want.entries(t, env)
	if len(got) != before+1 {
		t.Fatalf("audit entries of %s refusal %q = %d, want %d", want.provider, want.reason, len(got), before+1)
	}

	if got[0].Subject != "sign-in:"+want.provider {
		t.Fatalf("audit subject = %q, want sign-in:%s", got[0].Subject, want.provider)
	}
}

// auditReasonOf returns the reason of the entry e, from the field or from the
// change with the key reason.
func auditReasonOf(e *auditListItem) string {
	if e.Reason != "" {
		return e.Reason
	}

	return auditChangeOf(e, "reason")
}

// auditChangeOf returns the new value of the change with key in entry e, or "".
func auditChangeOf(e *auditListItem, key string) string {
	for i := range e.Changes {
		if e.Changes[i].Key == key {
			return e.Changes[i].New
		}
	}

	return ""
}

// noSignInFaults returns the faults of a provider that breaks no rule.
func noSignInFaults() oauthtest.Faults {
	return oauthtest.Faults{
		WrongIssuer: false, WrongAudience: false, WrongNonce: false, Expired: false, BadSignature: false,
		AlgNone: false, UnknownKey: false, SkipPKCE: false, ExtraAudience: false, AuthorizedParty: "",
		IssuedIn: 0, IgnoreMaxAge: false, TokenType: "", UserinfoStatus: 0, UserinfoBody: "", UserinfoType: "",
		UserinfoRedirect: "", TokenRedirect: "", AuthTime: time.Time{}, NoAuthTime: false, AuthMethods: nil,
		NoAuthMethods: false,
	}
}

// newSignInTestEnv starts one server with the test sign-in providers on store.
func newSignInTestEnv(t *testing.T, store e2e.Store) *e2e.Env {
	t.Helper()

	env := e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), store)
	checkReady(t.Context(), t, env)

	return env
}

// TestSignInBinaryRefusals sends refused OIDC and plain OAuth sign-ins to the
// server binary on each store, and checks the generic browser answer, that no
// session starts, and that each refusal writes one audit entry with its reason,
// provider and method.
func TestSignInBinaryRefusals(t *testing.T) {
	t.Parallel()

	if !e2e.UseBinaryServer() {
		t.Skip("the step proves the real server binary: set E2E_SERVER=binary")
	}

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()

			if db == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			env := newSignInTestEnv(t, db)
			checkOIDCBadIDToken(t, env)
			checkOIDCWrongState(t, env)
			checkOAuthMissingSub(t, env)
		})
	}
}

// checkOIDCBadIDToken sends a callback whose ID token fails the signature check.
func checkOIDCBadIDToken(t *testing.T, env *e2e.Env) {
	t.Helper()

	idp := env.IdentityProvider(t)
	faults := noSignInFaults()
	faults.BadSignature = true
	idp.SetFaults(faults)

	defer idp.SetFaults(noSignInFaults())

	want := refusalWant{provider: e2e.SignInProvider, reason: "ID token was refused", kind: "oidc"}
	before := len(want.entries(t, env))
	b := newBrowser(t, env)
	callback := b.startAndAuthorize(t)
	a := b.do(t, b.server, http.MethodGet, callback.String(), nil)

	if a.status != http.StatusBadRequest || !strings.Contains(a.body, "sign-in failed: start the sign-in again") {
		t.Fatalf("callback with a bad ID token = %d %s, want the generic 400", a.status, a.body)
	}

	if _, code := b.session(t); code == http.StatusOK {
		t.Fatal("a bad ID token started a session")
	}

	checkOneMoreRefusal(t, env, want, before)
}

// checkOIDCWrongState sends a callback whose state differs from the cookie.
func checkOIDCWrongState(t *testing.T, env *e2e.Env) {
	t.Helper()

	want := refusalWant{
		provider: e2e.SignInProvider, reason: "callback does not match the sign-in request", kind: "oidc",
	}
	before := len(want.entries(t, env))
	b := newBrowser(t, env)
	callback := b.startAndAuthorize(t)
	q := callback.Query()
	q.Set("state", q.Get("state")+"x")
	callback.RawQuery = q.Encode()

	if a := b.do(t, b.server, http.MethodGet, callback.String(), nil); a.status != http.StatusBadRequest {
		t.Fatalf("callback with another state = %d %s, want 400", a.status, a.body)
	}

	if _, code := b.session(t); code == http.StatusOK {
		t.Fatal("a callback with another state started a session")
	}

	checkOneMoreRefusal(t, env, want, before)
}

// checkOAuthMissingSub sends a plain OAuth user-info answer without sub.
func checkOAuthMissingSub(t *testing.T, env *e2e.Env) {
	t.Helper()

	hub := env.PlainIdentityProvider(t)
	body := `{"id":"` + e2e.PlainSignInProvider + `","mode":"oauth","displayName":"Hub",` +
		`"clientID":"` + e2e.PlainClientID + `","clientSecret":"` + e2e.PlainClientSecret + `",` +
		`"authorizationURL":"` + hub.AuthorizationEndpoint() + `","tokenURL":"` + hub.TokenEndpoint() + `",` +
		`"userinfoURL":"` + hub.UserinfoEndpoint() + `","autoCreate":true}`

	status, raw := env.FreshAdminAPIStatus(t.Context(), t, e2e.SessionRequest{
		Method: http.MethodPost, Path: "/api/server/sign-in-providers", Body: body,
	})
	if status != http.StatusCreated {
		t.Fatalf("create the plain OAuth provider = %d: %s", status, raw)
	}

	faults := noSignInFaults()
	faults.UserinfoBody = `{"id":"42","name":"Alice Doe","preferred_username":"alice","email":"alice@example.com"}`
	hub.SetFaults(faults)

	defer hub.SetFaults(noSignInFaults())

	want := refusalWant{
		provider: e2e.PlainSignInProvider, reason: "sign-in.subject-missing", kind: "oauth",
	}
	before := len(want.entries(t, env))
	idpClient := *hub.Client()
	idpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	b := newBrowser(t, env)
	a := b.signInWith(t, &idpClient, e2e.PlainSignInProvider)

	if a.status != http.StatusBadRequest || !strings.Contains(a.body, "sign-in failed: start the sign-in again") {
		t.Fatalf("callback without sub = %d %s, want the generic 400", a.status, a.body)
	}

	if _, code := b.session(t); code == http.StatusOK {
		t.Fatal("a user-info answer without sub started a session")
	}

	checkOneMoreRefusal(t, env, want, before)

	hub.SetFaults(noSignInFaults())

	ok := newBrowser(t, env)
	if a = ok.signInWith(t, &idpClient, e2e.PlainSignInProvider); a.status != http.StatusSeeOther {
		t.Fatalf("sign-in after the sub claim = %d %s, want 303", a.status, a.body)
	}

	if sess, code := ok.session(t); code != http.StatusOK || sess.Subject != e2e.PlainSignInProvider+":248289761001" {
		t.Fatalf("session after the sub claim = %d %+v", code, sess)
	}
}

// TestHeaderSignInRefusals sends refused trusted-header sign-ins on each store,
// through the server binary when E2E_SERVER=binary, and checks the answer, the
// session and the audit entry with the TCP peer.
func TestHeaderSignInRefusals(t *testing.T) {
	t.Parallel()

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()

			if db == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			if e2e.UseBinaryServer() {
				if _, ok := e2e.PrivateAddress(); !ok {
					t.Skip("this host has no private address for the trusted-header key URL: the server binary " +
						"refuses loopback addresses")
				}
			}

			runHeaderSignInRefusalsOnStore(t, db)
		})
	}
}

// providerVersion reads the version of the provider id from env.
func providerVersion(t *testing.T, env *e2e.Env, id string) int64 {
	t.Helper()

	status, raw, err := env.ServerAPIStatus(t.Context(), http.MethodGet, "/api/server/sign-in-providers/"+id, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("read the provider %s = %d, %v: %s", id, status, err, raw)
	}

	var p providerAnswer
	if decodeErr := json.Unmarshal([]byte(raw), &p); decodeErr != nil {
		t.Fatalf("decode the provider %s: %v", id, decodeErr)
	}

	return p.Version
}

// patchHeaderProxies sets the trusted proxies of the header provider to proxies.
func patchHeaderProxies(t *testing.T, env *e2e.Env, proxies string) {
	t.Helper()

	version := providerVersion(t, env, e2e.HeaderSignInProvider)
	body := `{"version":` + strconv.FormatInt(version, 10) + `,"header":{"trustedProxies":` + proxies + `}}`
	status, raw := env.FreshAdminAPIStatus(t.Context(), t, e2e.SessionRequest{
		Method: http.MethodPatch, Path: "/api/server/sign-in-providers/" + e2e.HeaderSignInProvider, Body: body,
	})
	if status != http.StatusOK {
		t.Fatalf("change the trusted proxies = %d: %s", status, raw)
	}
}

// createHeaderProvider creates the trusted-header provider through the API and
// returns its test issuer.
func createHeaderProvider(t *testing.T, env *e2e.Env) *proxytest.Proxy {
	t.Helper()

	proxy := env.HeaderIdentityProvider(t)
	body := `{"id":"` + e2e.HeaderSignInProvider + `","mode":"header","autoCreate":true,"header":{"name":"` +
		proxytest.Header + `","issuer":"` + proxytest.Issuer + `","audience":"` + proxytest.Audience +
		`","keyURL":"` + proxy.KeyURL() + `","trustedProxies":["127.0.0.1"]}}`

	status, raw := env.FreshAdminAPIStatus(t.Context(), t, e2e.SessionRequest{
		Method: http.MethodPost, Path: "/api/server/sign-in-providers", Body: body,
	})
	if status != http.StatusCreated || !strings.Contains(raw, `"allowedRanges":`) {
		t.Fatalf("create the header provider = %d: %s", status, raw)
	}

	return proxy
}

// runHeaderSignInRefusalsOnStore runs the trusted-header refusals on store.
func runHeaderSignInRefusalsOnStore(t *testing.T, store e2e.Store) {
	t.Helper()

	env := newSignInTestEnv(t, store)
	proxy := createHeaderProvider(t, env)
	target := env.URL + "/api/server/sign-in/" + e2e.HeaderSignInProvider + "?return=/console"

	patchHeaderProxies(t, env, `["10.0.0.5"]`)
	checkHeaderUntrustedProxy(t, env, proxy, target)
	patchHeaderProxies(t, env, `["127.0.0.1"]`)
	checkHeaderTokenRefusals(t, env, proxy, target)
	checkHeaderGoodSignIn(t, env, proxy, target)
}

// checkHeaderUntrustedProxy sends a valid token from the loopback peer, which
// the proxy list no longer holds, and checks the answer and the audit peer.
func checkHeaderUntrustedProxy(t *testing.T, env *e2e.Env, proxy *proxytest.Proxy, target string) {
	t.Helper()

	want := refusalWant{
		provider: e2e.HeaderSignInProvider, reason: "sign-in.untrusted-proxy", kind: "header",
	}
	before := len(want.entries(t, env))
	b := newBrowser(t, env)
	a := b.do(t, b.server, http.MethodGet, target, http.Header{proxytest.Header: {proxy.Token(t, "1001")}})

	if a.status != http.StatusUnauthorized || !strings.Contains(a.body, `"sign-in.untrusted-proxy"`) {
		t.Fatalf("sign-in from an unlisted peer = %d %s, want 401 sign-in.untrusted-proxy", a.status, a.body)
	}

	if _, code := b.session(t); code == http.StatusOK {
		t.Fatal("a sign-in from an unlisted peer started a session")
	}

	checkOneMoreRefusal(t, env, want, before)

	refused := want.entries(t, env)
	if len(refused) == 0 {
		t.Fatal("the refused header sign-in wrote no audit entry")
	}

	if got := auditChangeOf(&refused[0], "peer"); got != "127.0.0.1" {
		t.Fatalf("audit peer = %q, want the TCP peer 127.0.0.1", got)
	}
}

// checkHeaderTokenRefusals sends a forged token, an expired token, a malformed
// token, two tokens and no token from the trusted proxy.
func checkHeaderTokenRefusals(t *testing.T, env *e2e.Env, proxy *proxytest.Proxy, target string) {
	t.Helper()

	cases := headerRefusalCases(t, proxy)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bb := newBrowser(t, env)
			before := len(tc.want.entries(t, env))
			a := bb.do(t, bb.server, http.MethodGet, target, tc.headers())

			if a.status != http.StatusBadRequest ||
				!strings.Contains(a.body, "sign-in failed: start the sign-in again") {
				t.Fatalf("%s = %d %s, want the generic 400", tc.name, a.status, a.body)
			}

			if _, code := bb.session(t); code == http.StatusOK {
				t.Fatalf("%s started a session", tc.name)
			}

			checkOneMoreRefusal(t, env, tc.want, before)
		})
	}
}

// headerRefusalCase is one refused token request of the trusted header.
type headerRefusalCase struct {
	name    string
	headers func() http.Header
	want    refusalWant
}

// headerRefusalCases returns the refused token cases of the trusted header.
func headerRefusalCases(t *testing.T, proxy *proxytest.Proxy) []headerRefusalCase {
	t.Helper()

	answer := refusalWant{
		provider: e2e.HeaderSignInProvider, reason: "identity provider answer failed a check", kind: "header",
	}

	return []headerRefusalCase{
		{
			name: "a token of another key", want: answer,
			headers: func() http.Header { return http.Header{proxytest.Header: {proxy.ForgedToken(t, "1001")}} },
		},
		{
			name: "an expired token", want: answer,
			headers: func() http.Header { return http.Header{proxytest.Header: {proxy.ExpiredToken(t, "1001")}} },
		},
		{
			name: "a malformed token", want: answer,
			headers: func() http.Header { return http.Header{proxytest.Header: {"not.a.jwt"}} },
		},
		{
			name: "two tokens",
			want: refusalWant{
				provider: e2e.HeaderSignInProvider, reason: "sign-in input is not valid", kind: "header",
			},
			headers: func() http.Header {
				return http.Header{proxytest.Header: {proxy.Token(t, "1001"), proxy.Token(t, "1002")}}
			},
		},
		{
			name: "no token",
			want: refusalWant{
				provider: e2e.HeaderSignInProvider, reason: "request carries no sign-in assertion", kind: "header",
			},
			headers: func() http.Header { return http.Header{} },
		},
	}
}

// checkHeaderGoodSignIn signs in through the trusted header after the refusals.
func checkHeaderGoodSignIn(t *testing.T, env *e2e.Env, proxy *proxytest.Proxy, target string) {
	t.Helper()

	good := newBrowser(t, env)
	wantSignedIn(t, good.do(t, good.server, http.MethodGet, target,
		http.Header{proxytest.Header: {proxy.Token(t, "1001")}}))

	sess, code := good.session(t)
	if code != http.StatusOK || sess.Subject != e2e.HeaderSignInProvider+":1001" {
		t.Fatalf("session after the refusals = %d %+v, want %s:1001", code, sess, e2e.HeaderSignInProvider)
	}
}

// TestSignInProvidersUnavailable proves on the server binary and each store
// that the live and ready probes answer while the sign-in providers cannot be
// read, that an ordinary authenticated request fails closed with 503, that the
// refusal writes an audit entry, and that the server recovers after the table
// is back.
func TestSignInProvidersUnavailable(t *testing.T) {
	t.Parallel()

	if !e2e.UseBinaryServer() {
		t.Skip("the step stops and starts the real server binary: set E2E_SERVER=binary")
	}

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()

			if db == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			runProvidersUnavailableOnStore(t, db)
		})
	}
}

// runProvidersUnavailableOnStore damages the table of the stored sign-in
// providers while the server binary is stopped, starts the server again, and
// checks the probes, the refusal of an ordinary authenticated request and the
// audit entry. It then restores the table and checks that the server serves
// requests again.
func runProvidersUnavailableOnStore(t *testing.T, store e2e.Store) {
	t.Helper()

	ctx := t.Context()
	// The passkey env mounts the stored sign-in providers with a public URL and
	// no provider of the configuration, so the start records no provider and
	// reads none from the table.
	tofu := e2e.Install{Tool: e2e.ToolTofu, Label: "", Version: "", ChecksumSource: "", Dir: ""}
	env := e2e.NewEnvWithPasskeys(ctx, t, tofu, store)
	checkReady(ctx, t, env)

	env.StopServer(ctx, t)
	damageProviderTable(t, env)
	env.StartServer(ctx, t)

	checkProbesWithoutProviders(t, env)
	checkOrdinaryRequestRefused(t, env)
	restoreProviderTable(t, env)
	waitForProvidersBack(t, env)
	checkUnavailableRefusalAudit(t, env)
}

// damageProviderTable renames the table of the stored providers and makes an
// empty table with the old name, so each read fails with a missing column.
func damageProviderTable(t *testing.T, env *e2e.Env) {
	t.Helper()

	execSQL(t, env, `ALTER TABLE sign_in_providers RENAME TO sign_in_providers_unavailable`)
	execSQL(t, env, `CREATE TABLE sign_in_providers (x INTEGER)`)
}

// checkProbesWithoutProviders proves that the anonymous probes answer while
// the providers cannot be read, with no Authorization header and no extra
// body fields.
func checkProbesWithoutProviders(t *testing.T, env *e2e.Env) {
	t.Helper()

	if status, body, err := env.ServerAPIStatusBare(t.Context(), http.MethodGet, "/health/live"); err != nil ||
		status != http.StatusNoContent || body != "" {
		t.Fatalf("GET /health/live = %d %q, %v; want 204 with an empty body", status, body, err)
	}

	checkReady(t.Context(), t, env)
}

// checkOrdinaryRequestRefused proves that an ordinary authenticated request
// fails closed with 503 before its handler.
func checkOrdinaryRequestRefused(t *testing.T, env *e2e.Env) {
	t.Helper()

	status, body, err := env.ServerAPIStatus(t.Context(), http.MethodGet, "/api/user", "")
	if err != nil || status != http.StatusServiceUnavailable ||
		!strings.Contains(body, "sign-in.providers-unavailable") {
		t.Fatalf("ordinary request with the provider table unavailable = %d %q, %v; want 503 "+
			"sign-in.providers-unavailable", status, body, err)
	}
}

// checkUnavailableRefusalAudit proves that the refusal wrote one denied audit
// entry with the reason. It reads the server audit records from the store.
func checkUnavailableRefusalAudit(t *testing.T, env *e2e.Env) {
	t.Helper()

	entries, _ := env.ServerRecords(t.Context(), t)
	found := 0

	for i := range entries {
		reason := entries[i].Reason
		for j := range entries[i].Changes {
			if entries[i].Changes[j].Key == "reason" {
				reason = entries[i].Changes[j].New

				break
			}
		}

		if entries[i].Action == session.ActionSignIn && entries[i].Outcome == audit.OutcomeDenied &&
			strings.Contains(reason, "cannot read the sign-in providers") {
			found++
		}
	}

	if found == 0 {
		t.Fatal("the refusal with the provider table unavailable wrote no audit entry")
	}
}

// restoreProviderTable puts the table of the stored providers back.
func restoreProviderTable(t *testing.T, env *e2e.Env) {
	t.Helper()

	execSQL(t, env, `DROP TABLE sign_in_providers`)
	execSQL(t, env, `ALTER TABLE sign_in_providers_unavailable RENAME TO sign_in_providers`)
}

// waitForProvidersBack waits until the server reads the providers again and
// serves an ordinary request.
func waitForProvidersBack(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	for {
		status, body, err := env.ServerAPIStatus(ctx, http.MethodGet, "/api/server/sign-in-providers", "")
		if err == nil && status == http.StatusOK {
			return
		}

		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			t.Fatalf("ordinary request after the table was restored = %d %q, %v; want 200: %v",
				status, body, err, ctx.Err())
		case <-timer.C:
		}
	}
}
