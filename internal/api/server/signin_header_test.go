package server_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/proxytest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// Addresses of the connections of the tests.
const (
	proxyConn    = "10.0.0.5:40000"
	strangerConn = "203.0.113.9:40000"
	strangerIP   = "203.0.113.9"
)

// headerEnv is a provider environment with the stored provider "iap", which
// trusts the header of the proxy.
type headerEnv struct {
	providerEnv

	proxy *proxytest.Proxy
	// served is the handler behind the removal of the forged headers, as the
	// server serves it.
	served http.Handler
}

// newHeaderEnv starts the issuer of the proxy and creates its provider through
// the API. The provider trusts one address.
func newHeaderEnv(t *testing.T) headerEnv {
	t.Helper()

	return newHeaderEnvOn(t, newProviderEnv(t))
}

// newHeaderEnvOn is newHeaderEnv over the provider environment e.
func newHeaderEnvOn(t *testing.T, e providerEnv) headerEnv {
	t.Helper()

	e.casTrust.proxy = proxytest.New(t, e.clock.Now)

	rec := e.adminDo(t, http.MethodPost, "/api/server/sign-in-providers",
		headerBody(e.casTrust.proxy.KeyURL(), `["10.0.0.5"]`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create the header provider = %d %s, want 201", rec.Code, rec.Body.String())
	}

	return headerEnv{providerEnv: e, proxy: e.casTrust.proxy, served: e.handler.RemoveUntrustedHeaders(e.handler)}
}

// headerBody is the body of a new provider "iap" with the key URL and the JSON
// list proxies.
func headerBody(keyURL, proxies string) string {
	return `{"id":"iap","mode":"header","header":{"name":"` + proxytest.Header + `","issuer":"` + proxytest.Issuer +
		`","audience":"` + proxytest.Audience + `","keyURL":"` + keyURL + `","trustedProxies":` + proxies + `}}`
}

// open sends the start of a sign-in through the provider iap from the address
// conn, with the headers.
func (e headerEnv) open(t *testing.T, conn, query string, headers http.Header) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/server/sign-in/iap"+query, http.NoBody)
	req.RemoteAddr = conn
	req.Header = headers

	rec := httptest.NewRecorder()
	e.served.ServeHTTP(rec, req)

	return rec
}

// removals returns the audit entries of the requests whose header the server
// removed and that are no sign-in.
func (e headerEnv) removals(t *testing.T) []audit.Entry {
	t.Helper()

	var out []audit.Entry

	entries := e.serverEntries(t)
	for i := range entries {
		if strings.HasPrefix(entries[i].Reason, "sign-in.untrusted-proxy") {
			out = append(out, entries[i])
		}
	}

	return out
}

// token returns the headers of a request with the token raw.
func token(raw string) http.Header { return http.Header{proxytest.Header: {raw}} }

// checkUntrusted fails unless rec is the 401 of a request that did not come
// through the proxy, with no session, and the audit log holds one entry with
// the reason and the address of the connection.
func (e headerEnv) checkUntrusted(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()

	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), `"sign-in.untrusted-proxy"`) ||
		cookieOf(rec, apiserver.SessionCookie) != nil {
		t.Fatalf("sign-in = %d %s, want 401 sign-in.untrusted-proxy with no session", rec.Code, rec.Body.String())
	}

	e.checkOneRefusal(t, "iap", "sign-in.untrusted-proxy")

	// The refusal names the provider. A second entry for the removal
	// would name the server, so the provider count cannot catch it.
	if n := len(e.removals(t)); n != 0 {
		t.Fatalf("separate header removals for the refused sign-in = %d, want 0", n)
	}

	if got := e.refusedPeer(t); got != strangerIP {
		t.Fatalf("audit peer = %q, want %q", got, strangerIP)
	}

	if n := e.proxy.KeyReads(); n != 0 {
		t.Fatalf("an untrusted request made %d reads of the keys, want 0", n)
	}
}

// refusedPeer returns the peer of the refused sign-in through iap in the audit
// log.
func (e headerEnv) refusedPeer(t *testing.T) string {
	t.Helper()

	entries := e.serverEntries(t)
	for i := range entries {
		if entries[i].Action != session.ActionSignIn || entries[i].Outcome == audit.OutcomeSuccess {
			continue
		}

		for _, c := range entries[i].Changes {
			if c.Key == "peer" {
				return c.New
			}
		}
	}

	return ""
}

// TestHeaderSignInRefusals sends sign-ins with a signed header to the server.
// Only a valid token from the proxy opens a session. Each layer refuses alone:
// the address of the connection with a valid token, and the signature from the
// address of the proxy.
func TestHeaderSignInRefusals(t *testing.T) {
	t.Parallel()

	t.Run("a valid token from the proxy", func(t *testing.T) {
		t.Parallel()

		e := newHeaderEnv(t)

		rec := e.open(t, proxyConn, "?return=/console/stacks", token(e.proxy.Token(t, "0001")))
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/console/stacks" ||
			cookieOf(rec, apiserver.SessionCookie) == nil || cookieOf(rec, apiserver.SignInCookie) != nil {
			t.Fatalf("sign-in = %d %v %s, want 303 to /console/stacks with a session", rec.Code, rec.Header(),
				rec.Body.String())
		}

		e.checkSource(t, "iap:0001", principal.SourceHeader)
	})

	t.Run("a stored provider with an empty proxy list", func(t *testing.T) {
		t.Parallel()

		e := newDamagedEnv(t, func(p *session.ProviderConfig) { p.HeaderTrustedProxies = nil })
		rec := e.open(t, proxyConn, "", token(e.proxy.Token(t, "0001")))
		if rec.Code < http.StatusBadRequest || cookieOf(rec, apiserver.SessionCookie) != nil {
			t.Fatalf("sign-in with an empty proxy list = %d, want a refusal with no session", rec.Code)
		}
	})

	t.Run("a valid token from another address", func(t *testing.T) {
		t.Parallel()

		e := newHeaderEnv(t)
		e.checkUntrusted(t, e.open(t, strangerConn, "", token(e.proxy.Token(t, "0001"))))
	})

	t.Run("forwarded headers with the address of the proxy", func(t *testing.T) {
		t.Parallel()

		e := newHeaderEnv(t)
		h := token(e.proxy.Token(t, "0001"))
		h.Set("X-Forwarded-For", "10.0.0.5")
		h.Set("Forwarded", "for=10.0.0.5")
		h.Set("X-Real-IP", "10.0.0.5")

		e.checkUntrusted(t, e.open(t, strangerConn, "", h))
	})

	t.Run("a provider that was disabled during the sign-in", func(t *testing.T) {
		t.Parallel()

		e := newHeaderEnv(t)

		rec := e.adminDo(t, http.MethodPatch, "/api/server/sign-in-providers/iap", `{"version":1,"enabled":false}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("disable = %d %s, want 200", rec.Code, rec.Body.String())
		}

		if rec = e.open(t, proxyConn, "", token(e.proxy.Token(t, "0001"))); rec.Code != http.StatusNotFound {
			t.Fatalf("sign-in through a disabled provider = %d, want 404", rec.Code)
		}

		e.stale.Store(true)

		// The answer is the one for an unknown provider, also when the provider
		// was on at the lookup.
		rec = e.open(t, proxyConn, "", token(e.proxy.Token(t, "0001")))
		if rec.Code != http.StatusNotFound || cookieOf(rec, apiserver.SessionCookie) != nil {
			t.Fatalf("sign-in through a provider that went off = %d %s, want 404 with no session",
				rec.Code, rec.Body.String())
		}

		e.checkOneRefusal(t, "iap", "sign-in provider is off")
	})

	for name, tc := range map[string]struct {
		headers func(t *testing.T, p *proxytest.Proxy) http.Header
		reason  string
	}{
		"a token of another key": {func(t *testing.T, p *proxytest.Proxy) http.Header {
			t.Helper()

			return token(p.ForgedToken(t, "0001"))
		}, "identity provider answer failed a check"},
		"an expired token": {func(t *testing.T, p *proxytest.Proxy) http.Header {
			t.Helper()

			return token(p.ExpiredToken(t, "0001"))
		}, "identity provider answer failed a check"},
		"a name with no signature": {func(*testing.T, *proxytest.Proxy) http.Header {
			return token("0001")
		}, "identity provider answer failed a check"},
		"two tokens": {func(t *testing.T, p *proxytest.Proxy) http.Header {
			t.Helper()

			return http.Header{proxytest.Header: {p.Token(t, "0001"), p.Token(t, "0002")}}
		}, "sign-in input is not valid"},
		"no token": {func(*testing.T, *proxytest.Proxy) http.Header {
			return http.Header{}
		}, "request carries no sign-in assertion"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newHeaderEnv(t)
			checkGenericRefusal(t, e.open(t, proxyConn, "", tc.headers(t, e.proxy)))
			e.checkOneRefusal(t, "iap", tc.reason)
		})
	}
}

// TestHeaderSignInRoutes proves that a sign-in with a trusted header proves no
// new authentication, takes only a return path of this server, and has no
// callback.
func TestHeaderSignInRoutes(t *testing.T) {
	t.Parallel()

	e := newHeaderEnv(t)

	for query, want := range map[string]struct {
		text   string
		status int
	}{
		"?fresh=1":                     {`"sign-in.fresh-unsupported"`, http.StatusBadRequest},
		"?return=https://evil.example": {"return", http.StatusBadRequest},
		"/callback":                    {"provider", http.StatusNotFound},
	} {
		rec := e.open(t, proxyConn, query, token(e.proxy.Token(t, "0001")))
		if rec.Code != want.status || !strings.Contains(rec.Body.String(), want.text) ||
			cookieOf(rec, apiserver.SessionCookie) != nil {
			t.Errorf("%s = %d %s, want %d with %q and no session", query, rec.Code, rec.Body.String(), want.status,
				want.text)
		}
	}
}

// TestHeaderProviderRequests proves that the provider routes refuse a provider
// that reads a header with no signature or from each address, store nothing for
// it, and show the effective settings of a valid one.
func TestHeaderProviderRequests(t *testing.T) {
	t.Parallel()

	const (
		path   = "/api/server/sign-in-providers"
		keyURL = "https://proxy.example/jwks.json"
	)

	e := newProviderEnv(t)
	valid := headerBody(keyURL, `["10.0.0.5","2001:db8::/32"]`)

	for name, body := range map[string]string{
		"the mode plain":           strings.Replace(valid, `"mode":"header"`, `"mode":"plain"`, 1),
		"the header mode plain":    strings.Replace(valid, `"header":{`, `"header":{"mode":"plain",`, 1),
		"the preset plain":         strings.Replace(valid, `"header":{`, `"header":{"preset":"plain",`, 1),
		"algorithms":               strings.Replace(valid, `"header":{`, `"header":{"algorithms":["none"],`, 1),
		"no header object":         `{"id":"iap","mode":"header"}`,
		"no issuer":                strings.Replace(valid, `"issuer":"`+proxytest.Issuer+`",`, "", 1),
		"no key URL":               strings.Replace(valid, `"keyURL":"`+keyURL+`",`, "", 1),
		"the header Authorization": strings.Replace(valid, proxytest.Header, "Authorization", 1),
		"client secret":            strings.Replace(valid, `"id":"iap",`, `"id":"iap",`+secretField+`,`, 1),
		"no proxy":                 headerBody(keyURL, `[]`),
		"null proxies":             headerBody(keyURL, `null`),
		"each address":             headerBody(keyURL, `["0.0.0.0/0"]`),
		"host bits":                headerBody(keyURL, `["10.0.0.5/24"]`),
		"a host name":              headerBody(keyURL, `["proxy.example"]`),
		"an address with a zone":   headerBody(keyURL, `["fe80::1%eth0"]`),
		"an address with a port":   headerBody(keyURL, `["10.0.0.5:443"]`),
		"a private key URL":        headerBody("https://10.0.0.5/jwks.json", `["10.0.0.5"]`),
		"a metadata key URL":       headerBody("https://169.254.169.254/jwks.json", `["10.0.0.5"]`),
		"a localhost key URL":      headerBody("https://localhost/jwks.json", `["10.0.0.5"]`),
		"a long entry":             headerBody(keyURL, `["`+strings.Repeat("1", 65)+`"]`),
		"header object of OIDC": `{"id":"iap","issuer":"https://idp.example","clientID":"x",` + secretField + `,` +
			`"header":{"trustedProxies":["10.0.0.5"]}}`,
		"empty header object of OIDC": `{"id":"iap","issuer":"https://idp.example","clientID":"x",` + secretField + `,"header":{}}`,
	} {
		if rec := e.adminDo(t, http.MethodPost, path, body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: create = %d %s, want 400", name, rec.Code, rec.Body.String())
		}
	}

	if rec := e.adminDo(t, http.MethodGet, path+"/iap", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("read after the refused creates = %d, want 404", rec.Code)
	}

	checkHeaderChanges(t, &e, path, valid)
}

// TestALBProviderKeepsItsKeyURL proves that no change and no new provider with
// the same ID moves the keys of a load balancer to another host. The signer ARN
// is a public text of the token, so who controls the key URL could sign in as
// each person.
func TestALBProviderKeepsItsKeyURL(t *testing.T) {
	t.Parallel()

	const path = "/api/server/sign-in-providers"

	body := func(partition, region, keyURL string) string {
		return `{"id":"iap","displayName":"ALB","mode":"header","header":{"preset":"aws-alb","issuer":"https://idp.example",` +
			`"signerArn":"arn:` + partition + `:elasticloadbalancing:` + region +
			`:111122223333:loadbalancer/app/test/50dc6c495c0c9188","keyURL":"` + keyURL +
			`","trustedProxies":["10.0.0.5"]}}`
	}

	for name, tc := range map[string]struct {
		partition, region, keyURL string
		want                      int
	}{
		"standard partition": {
			"aws", "eu-west-1", "https://public-keys.auth.elb.eu-west-1.amazonaws.com/", http.StatusBadRequest,
		},
		"another partition": {"aws-us-gov", "us-gov-west-1", "https://keys.example/", http.StatusConflict},
	} {
		e := newProviderEnv(t)

		created := e.adminDo(t, http.MethodPost, path, body(tc.partition, tc.region, tc.keyURL))
		if created.Code != http.StatusCreated {
			t.Fatalf("%s: create = %d %s", name, created.Code, created.Body.String())
		}

		change := `{"version":1,"header":{"keyURL":"https://evil.example/"}}`
		if rec := e.adminDo(t, http.MethodPatch, path+"/iap", change); rec.Code != tc.want {
			t.Errorf("%s: change of the key URL = %d %s, want %d", name, rec.Code, rec.Body.String(), tc.want)
		}

		if rec := e.adminDo(t, http.MethodDelete, path+"/iap", ""); rec.Code/100 != 2 {
			t.Fatalf("%s: delete = %d %s", name, rec.Code, rec.Body.String())
		}

		again := body(tc.partition, tc.region, "https://evil.example/")
		if rec := e.adminDo(t, http.MethodPost, path, again); rec.Code != tc.want {
			t.Errorf(
				"%s: the same ID with another key URL = %d %s, want %d",
				name,
				rec.Code,
				rec.Body.String(),
				tc.want,
			)
		}
	}
}

// checkHeaderChanges proves that the create of the body valid shows the settings,
// that a change to settings that a provider cannot have is refused and changes
// nothing, and that a change of the proxies works.
func checkHeaderChanges(t *testing.T, e *providerEnv, path, valid string) {
	t.Helper()

	const settings = `"header":{"preset":"custom","name":"X-Auth-Token","issuer":"https://proxy.example",` +
		`"audience":"dustpan","keyURL":"https://proxy.example/jwks.json","signerArn":"","clientID":"",` +
		`"trustedProxies":["10.0.0.5/32","2001:db8::/32"],"allowedRanges":[],"algorithms":["`

	rec := e.adminDo(t, http.MethodPost, path, valid)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), settings) ||
		!strings.Contains(rec.Body.String(), `"clientSecretSet":false`) ||
		strings.Contains(rec.Body.String(), "HS256") {
		t.Fatalf("create = %d %s, want 201 with the settings", rec.Code, rec.Body.String())
	}

	for name, change := range map[string]struct {
		body string
		want int
	}{
		"no proxy":            {`{"version":1,"header":{"trustedProxies":[]}}`, http.StatusBadRequest},
		"a bad proxy":         {`{"version":1,"header":{"trustedProxies":["x"]}}`, http.StatusBadRequest},
		"empty header object": {`{"version":1,"header":{}}`, http.StatusBadRequest},
		"the mode plain":      {`{"version":1,"header":{"mode":"plain"}}`, http.StatusBadRequest},
		"another mode":        {`{"version":1,"mode":"cas"}`, http.StatusBadRequest},
		"a private key URL":   {`{"version":1,"header":{"keyURL":"https://10.0.0.5/k"}}`, http.StatusBadRequest},
		"another issuer":      {`{"version":1,"header":{"issuer":"https://evil.example"}}`, http.StatusConflict},
		"another key URL":     {`{"version":1,"header":{"keyURL":"https://evil.example/k"}}`, http.StatusConflict},
	} {
		if rec = e.adminDo(t, http.MethodPatch, path+"/iap", change.body); rec.Code != change.want {
			t.Errorf("%s: change = %d %s, want %d", name, rec.Code, rec.Body.String(), change.want)
		}
	}

	if rec = e.adminDo(t, http.MethodGet, path+"/iap", ""); !strings.Contains(rec.Body.String(), settings) ||
		!strings.Contains(rec.Body.String(), `"version":1`) {
		t.Fatalf("read after the refused changes = %s, want the first settings", rec.Body.String())
	}

	rec = e.adminDo(t, http.MethodPatch, path+"/iap", `{"version":1,"header":{"trustedProxies":["10.0.0.6"]}}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"trustedProxies":["10.0.0.6/32"]`) {
		t.Fatalf("change of the proxies = %d %s, want 200 with the new list", rec.Code, rec.Body.String())
	}
}

// TestHeaderSignInChecksThePeerWithNoRemoval sends a forged header straight to
// the sign-in route, as if the removal in front of the routes did not exist. The
// sign-in method refuses the address of the connection alone.
func TestHeaderSignInChecksThePeerWithNoRemoval(t *testing.T) {
	t.Parallel()

	e := newHeaderEnv(t)
	e.served = e.handler

	h := token(e.proxy.Token(t, "0001"))
	h.Set("X-Forwarded-For", "10.0.0.5")

	e.checkUntrusted(t, e.open(t, strangerConn, "", h))
}

// TestForgedHeaderNeverReachesAHandler proves that no handler gets a trusted
// header from another address than a proxy of the provider, that the audit log
// names the provider and the address of the connection, and that a flood writes
// one entry.
func TestForgedHeaderNeverReachesAHandler(t *testing.T) {
	t.Parallel()

	e := newHeaderEnv(t)

	var got http.Header

	served := e.handler.RemoveUntrustedHeaders(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = r.Header
	}))
	send := func(conn string, h http.Header) http.Header {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/user", http.NoBody)
		req.RemoteAddr, req.Header = conn, h
		served.ServeHTTP(httptest.NewRecorder(), req)

		return got
	}

	if send(proxyConn, token("a.b.c")).Get(proxytest.Header) != "a.b.c" || len(e.removals(t)) != 0 {
		t.Fatalf("the handler got %v from the proxy, want the header and no entry", got)
	}

	for range 5 {
		h := http.Header{
			proxytest.Header: {"a.b.c"}, "x_auth_token": {"a.b.c"}, "X-Forwarded-For": {"10.0.0.5"}, "Accept": {"*/*"},
		}
		if left := send(strangerConn, h); len(left) != 2 || left.Get("Accept") == "" {
			t.Fatalf("the handler got %v, want no trusted header and each other header", left)
		}
	}

	entries := e.removals(t)
	if len(entries) != 1 {
		t.Fatalf("5 forged headers wrote %d entries, want 1", len(entries))
	}

	if en := entries[0]; en.Outcome != audit.OutcomeDenied || en.Action != session.ActionSignIn ||
		en.Subject != "sign-in:iap" || !strings.Contains(en.Reason, "provider iap ") ||
		!strings.Contains(en.Reason, "peer "+strangerIP) {
		t.Fatalf("entry = %+v, want a denied sign-in with the provider iap and the peer", en)
	}
}

// TestRemovedHeaderIsRecordedAfterAPanic proves that a handler that panics does
// not hide the audit entry of a removed header.
func TestRemovedHeaderIsRecordedAfterAPanic(t *testing.T) {
	t.Parallel()

	e := newHeaderEnv(t)
	served := e.handler.RemoveUntrustedHeaders(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	}))

	func() {
		defer func() {
			p := recover()
			if err, ok := p.(error); !ok || !errors.Is(err, http.ErrAbortHandler) {
				t.Errorf("panic = %v, want http.ErrAbortHandler", p)
			}
		}()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/user", http.NoBody)
		req.RemoteAddr, req.Header = strangerConn, token("a.b.c")
		served.ServeHTTP(httptest.NewRecorder(), req)
	}()

	if n := len(e.removals(t)); n != 1 {
		t.Fatalf("a panic left %d entries, want 1", n)
	}
}

// TestRemovedHeadersFollowTheProviders proves that a change of the proxy list
// applies to the removal after 10 seconds, that a disabled provider has no
// header to remove, and that a sign-in uses the new list at once.
func TestRemovedHeadersFollowTheProviders(t *testing.T) {
	t.Parallel()

	const path = "/api/server/sign-in-providers/iap"

	e := newHeaderEnv(t)

	reaches := func(from string) bool {
		reached := false
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/user", http.NoBody)
		req.RemoteAddr, req.Header = from, token("a.b.c")

		e.handler.RemoveUntrustedHeaders(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			reached = r.Header.Get(proxytest.Header) != ""
		})).ServeHTTP(httptest.NewRecorder(), req)

		return reached
	}

	if reaches(strangerConn) {
		t.Fatal("a forged header reached the handler")
	}

	rec := e.adminDo(t, http.MethodPatch, path, `{"version":1,"header":{"trustedProxies":["`+strangerIP+`"]}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("change = %d %s, want 200", rec.Code, rec.Body.String())
	}

	e.clock.Add(11 * time.Second)

	if !reaches(strangerConn) {
		t.Fatal("the header of a new proxy was removed 11 seconds after the change")
	}

	rec = e.open(t, proxyConn, "", token(e.proxy.Token(t, "0001")))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("sign-in from the removed proxy = %d, want 401", rec.Code)
	}

	if rec = e.adminDo(t, http.MethodPatch, path, `{"version":2,"enabled":false}`); rec.Code != http.StatusOK {
		t.Fatalf("disable = %d %s, want 200", rec.Code, rec.Body.String())
	}

	before := len(e.removals(t))

	e.clock.Add(11 * time.Second)

	// The address proxyConn is not a proxy of the provider any more, so only the
	// disabled provider lets its header pass.
	if !reaches(proxyConn) || len(e.removals(t)) != before {
		t.Fatal("the server removed a header that no enabled provider reads")
	}
}

// listFaultStore is a store whose list of the providers fails while down is
// set.
type listFaultStore struct {
	session.ProviderConfigStore

	down  atomic.Bool
	reads atomic.Int64
}

func (s *listFaultStore) ListProviderConfigs(ctx context.Context) ([]session.ProviderConfig, error) {
	s.reads.Add(1)

	if s.down.Load() {
		return nil, errStepProvidersDown
	}

	return s.ProviderConfigStore.ListProviderConfigs(ctx)
}

// TestProbesNeedNoHeaderRules checks the first request after startup. A probe
// must reach its handler without waiting for a read of the sign-in providers.
// An ordinary request on the same server still needs that first read.
func TestProbesNeedNoHeaderRules(t *testing.T) {
	t.Parallel()

	for _, path := range []string{"/health/live", "/health/ready", "/health/ready/api"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			store := &listFaultStore{ProviderConfigStore: nil, down: atomic.Bool{}, reads: atomic.Int64{}}
			e := newProviderEnvStore(t, nil, func(s *sqlite.Store) session.ProviderConfigStore {
				store.ProviderConfigStore = s

				return store
			})

			store.down.Store(true)
			before := store.reads.Load()
			handler := e.handler.RemoveUntrustedHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))

			send := func(target string) int {
				req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, http.NoBody)
				req.RemoteAddr, req.Header = strangerConn, token("a.b.c")
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)

				return rec.Code
			}

			if code := send(path); code != http.StatusNoContent || store.reads.Load() != before {
				t.Fatalf("%s = %d, provider reads = %d, want 204 and no read", path, code, store.reads.Load()-before)
			}

			if code := send("/api/user"); code != http.StatusServiceUnavailable || store.reads.Load() == before {
				t.Fatalf(
					"ordinary request = %d, provider reads = %d, want 503 and a read",
					code,
					store.reads.Load()-before,
				)
			}
		})
	}
}

// TestNoRequestPassesBeforeTheFirstReadOfTheProviders proves that a server that
// has never read the providers refuses each request except a probe, and serves
// requests after the first good read.
func TestNoRequestPassesBeforeTheFirstReadOfTheProviders(t *testing.T) {
	t.Parallel()

	store := &listFaultStore{ProviderConfigStore: nil, down: atomic.Bool{}, reads: atomic.Int64{}}
	e := newProviderEnvStore(t, nil, func(s *sqlite.Store) session.ProviderConfigStore {
		store.ProviderConfigStore = s

		return store
	})

	store.down.Store(true)

	send := func(path string) (int, bool) {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
		req.RemoteAddr, req.Header = strangerConn, token("a.b.c")
		rec, reached := httptest.NewRecorder(), false

		e.handler.RemoveUntrustedHeaders(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			reached = true
		})).ServeHTTP(rec, req)

		return rec.Code, reached
	}

	for range 3 {
		if code, reached := send("/api/user"); code != http.StatusServiceUnavailable || reached {
			t.Fatalf(
				"request before the first read = %d, reached the handler: %t; want 503 and no handler",
				code,
				reached,
			)
		}

		// The second request comes in the time in which the server does not read
		// again, the third one after it.
		e.clock.Add(600 * time.Millisecond)
	}

	if _, reached := send("/health/ready"); !reached {
		t.Fatal("a probe did not reach its handler")
	}

	store.down.Store(false)
	e.clock.Add(2 * time.Second)

	if code, reached := send("/api/user"); code != http.StatusOK || !reached {
		t.Fatalf("request after a good read = %d, reached the handler: %t; want 200", code, reached)
	}
}

// TestRemovedHeadersKeepTheLastProviders proves that a read of the providers
// that fails keeps the last list, so a forged header still reaches no handler.
func TestRemovedHeadersKeepTheLastProviders(t *testing.T) {
	t.Parallel()

	store := &listFaultStore{ProviderConfigStore: nil, down: atomic.Bool{}, reads: atomic.Int64{}}
	e := newHeaderEnvOn(t, newProviderEnvStore(t, nil, func(s *sqlite.Store) session.ProviderConfigStore {
		store.ProviderConfigStore = s

		return store
	}))

	for _, down := range []bool{false, true} {
		store.down.Store(down)
		e.clock.Add(11 * time.Second)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/user", http.NoBody)
		req.RemoteAddr, req.Header = strangerConn, token("a.b.c")

		e.handler.RemoveUntrustedHeaders(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if r.Header.Get(proxytest.Header) != "" {
				t.Errorf("a forged header reached the handler, store down: %t", down)
			}
		})).ServeHTTP(httptest.NewRecorder(), req)
	}
}
