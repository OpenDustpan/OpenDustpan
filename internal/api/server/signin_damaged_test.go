package server_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/proxytest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
)

// damagedStore shows the stored provider iap with the change of edit, as a store
// shows a row that was changed behind the API.
type damagedStore struct {
	session.ProviderConfigStore

	edit *func(*session.ProviderConfig)
}

// unreadableProxies damages p as a store shows a row whose list of proxies does
// not decode. The name of its header is damaged too.
func unreadableProxies(p *session.ProviderConfig) {
	p.HeaderName, p.HeaderTrustedProxies = "X-Other", nil
	p.Unreadable = []string{session.SettingTrustedProxies}
}

func (s damagedStore) GetProviderConfig(ctx context.Context, id string) (session.ProviderConfig, error) {
	p, err := s.ProviderConfigStore.GetProviderConfig(ctx, id)

	return s.damage(p), err
}

func (s damagedStore) ListProviderConfigs(ctx context.Context) ([]session.ProviderConfig, error) {
	list, err := s.ProviderConfigStore.ListProviderConfigs(ctx)
	for i := range list {
		list[i] = s.damage(list[i])
	}

	return list, err
}

func (s damagedStore) damage(p session.ProviderConfig) session.ProviderConfig {
	if *s.edit != nil && p.ID == "iap" {
		(*s.edit)(&p)
	}

	return p
}

// newDamagedEnv is newHeaderEnv with the provider iap damaged by edit after its
// creation, and a second header provider, edge, that is sound and reads the
// header X-Edge from the proxy 10.0.0.7.
func newDamagedEnv(t *testing.T, edit func(*session.ProviderConfig)) headerEnv {
	t.Helper()

	damage := new(func(*session.ProviderConfig))
	e := newHeaderEnvOn(t, newProviderEnvStore(t, nil, func(s *sqlite.Store) session.ProviderConfigStore {
		return damagedStore{ProviderConfigStore: s, edit: damage}
	}))

	body := strings.NewReplacer(`"id":"iap"`, `"id":"edge"`, proxytest.Header, "X-Edge").
		Replace(headerBody(e.proxy.KeyURL(), `["10.0.0.7"]`))
	if rec := e.adminDo(t, http.MethodPost, "/api/server/sign-in-providers", body); rec.Code != http.StatusCreated {
		t.Fatalf("create edge = %d %s, want 201", rec.Code, rec.Body.String())
	}

	*damage = edit

	e.clock.Add(11 * time.Second)

	return e
}

// identityHeaders returns the headers that a client forges in these tests: the
// header of each provider and of each preset.
func identityHeaders() []string {
	return []string{"X-Other", "X-Edge", "X-Goog-Iap-Jwt-Assertion", "X-Amzn-Oidc-Data"}
}

// TestADamagedProviderKeepsNoForgedHeader proves that with a damaged header
// provider the server still serves requests, and that no forged identity header
// reaches a handler: neither the header of a provider nor the header of a
// preset. The proxy of the sound provider keeps its own header.
func TestADamagedProviderKeepsNoForgedHeader(t *testing.T) {
	t.Parallel()

	e := newDamagedEnv(t, unreadableProxies)

	for conn, want := range map[string][]string{
		strangerConn:     nil,
		"10.0.0.5:40000": nil,
		"10.0.0.7:40000": {"X-Edge"},
	} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/user", http.NoBody)
		req.RemoteAddr = conn

		for _, name := range identityHeaders() {
			req.Header.Set(name, "a.b.c")
		}

		var kept []string

		reached := false

		e.handler.RemoveUntrustedHeaders(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			reached = true

			for _, name := range identityHeaders() {
				if r.Header.Get(name) != "" {
					kept = append(kept, name)
				}
			}
		})).ServeHTTP(httptest.NewRecorder(), req)

		if !reached || !slices.Equal(kept, want) {
			t.Errorf("from %s: reached the handler %t with the headers %v, want true and %v", conn, reached, kept, want)
		}
	}
}

// TestADamagedProviderSignsNobodyIn proves that a valid token opens no session
// through the damaged provider, from its old proxy too, that a forged header
// authenticates no API request, and that the other credentials still work.
func TestADamagedProviderSignsNobodyIn(t *testing.T) {
	t.Parallel()

	e := newDamagedEnv(t, unreadableProxies)
	valid := e.proxy.Token(t, "0001")

	for _, conn := range []string{strangerConn, "10.0.0.5:40000", "10.0.0.7:40000"} {
		headers := http.Header{}
		for _, name := range append([]string{proxytest.Header}, identityHeaders()...) {
			headers.Set(name, valid)
		}

		rec := e.open(t, conn, "", headers)
		if rec.Code < http.StatusBadRequest || len(rec.Result().Cookies()) != 0 {
			t.Errorf("sign-in from %s = %d with %d cookies, want a refusal with none", conn, rec.Code,
				len(rec.Result().Cookies()))
		}

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/server/sign-in-providers", http.NoBody)
		req.RemoteAddr, req.Header = conn, headers.Clone()

		api := httptest.NewRecorder()
		e.served.ServeHTTP(api, req)

		if api.Code != http.StatusUnauthorized {
			t.Errorf("API request from %s with forged headers only = %d, want 401", conn, api.Code)
		}
	}

	if rec := e.adminDo(t, http.MethodGet, "/api/server/sign-in-providers", ""); rec.Code != http.StatusOK {
		t.Errorf("API request with a token = %d, want 200", rec.Code)
	}
}

// damageReports returns the number of the reports of the damaged provider iap in
// entries. It checks that each names iap alone and gives a way in.
func damageReports(t *testing.T, entries []audit.Entry) int {
	t.Helper()

	reports := 0

	for i := range entries {
		if strings.HasPrefix(entries[i].Reason, "a stored sign-in provider is damaged and signs nobody in: iap: ") {
			reports++

			// The reason ends with the command that gives a way in, and holds no
			// route of the request that started the read.
			if !strings.HasSuffix(
				entries[i].Reason,
				". If nobody can sign in, run opendustpan host create-temp-admin --reason <text> <person> on the server host",
			) {
				t.Errorf("audit reason = %q, want the command at its end", entries[i].Reason)
			}

			if !strings.Contains(entries[i].Reason, "iap: ") || strings.Contains(entries[i].Reason, "edge") {
				t.Errorf("audit reason = %q, want iap only", entries[i].Reason)
			}
		}
	}

	return reports
}

// TestADamagedProviderIsVisible proves that the API marks the damaged provider,
// that the server writes one audit entry for it and not one for each request,
// and that an administrator can delete it.
func TestADamagedProviderIsVisible(t *testing.T) {
	t.Parallel()

	e := newDamagedEnv(t, unreadableProxies)

	for range 3 {
		e.open(t, strangerConn, "", http.Header{})
		e.clock.Add(11 * time.Second)
	}

	reports := damageReports(t, e.serverEntries(t))
	if reports != 1 {
		t.Errorf("the audit log has %d entries for the damaged provider, want 1", reports)
	}

	got := decodeProvider(t, e.adminDo(t, http.MethodGet, "/api/server/sign-in-providers/iap", ""))
	if !slices.Equal(got.Unreadable, []string{"header.trustedProxies"}) {
		t.Errorf("unreadable = %v, want header.trustedProxies", got.Unreadable)
	}

	if !strings.Contains(got.Damage, "header.trustedProxies") {
		t.Errorf("damage = %q, want the name of the setting", got.Damage)
	}

	edge := decodeProvider(t, e.adminDo(t, http.MethodGet, "/api/server/sign-in-providers/edge", ""))
	if edge.Damage != "" {
		t.Errorf("damage of a sound provider = %q, want none", edge.Damage)
	}

	rec := e.adminDo(t, http.MethodDelete, "/api/server/sign-in-providers/iap", "")
	if rec.Code != http.StatusNoContent {
		t.Errorf("delete of the damaged provider = %d %s, want 204", rec.Code, rec.Body.String())
	}
}

// TestADamagedHeaderNameRemovesNoCredential proves that a damaged header name
// that no provider can have, also of a disabled provider, does not remove that
// header from requests. An administrator can then still sign in and delete the
// provider. The headers of the presets are still removed.
func TestADamagedHeaderNameRemovesNoCredential(t *testing.T) {
	t.Parallel()

	for _, name := range []string{
		"Authorization", "cookie", "Private-Token", "X-Forwarded-For", "x-FORWARDED-for", "X_Other",
		"X-Du\u017ftpan-Csrf", "",
	} {
		for _, enabled := range []bool{true, false} {
			t.Run(name+" "+strconv.FormatBool(enabled), func(t *testing.T) {
				t.Parallel()

				e := newDamagedEnv(t, func(p *session.ProviderConfig) { p.HeaderName, p.Enabled = name, enabled })
				req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/user", http.NoBody)
				req.RemoteAddr = strangerConn
				req.Header = http.Header{
					"Authorization": {
						"Bearer x",
					},
					"Cookie":          {"a=b"},
					"Private-Token":   {"p"},
					"X-Forwarded-For": {"f"},
					"X_Other":         {"o"},
					"X-Dustpan-Csrf":  {"1"},
				}
				want := req.Header.Clone()

				req.Header.Set("X-Goog-Iap-Jwt-Assertion", "a.b.c")

				var got http.Header

				e.handler.RemoveUntrustedHeaders(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					got = r.Header.Clone()
				})).ServeHTTP(httptest.NewRecorder(), req)

				if !maps.EqualFunc(got, want, slices.Equal) {
					t.Errorf("the handler sees %v, want %v", got, want)
				}
			})
		}
	}
}

// TestAnOldHeaderNameIsReported proves that a stored provider with a header name
// that the rules now refuse signs nobody in, and that the API and the audit log
// say which name to change. A line break in the name stays quoted.
func TestAnOldHeaderNameIsReported(t *testing.T) {
	t.Parallel()

	e := newDamagedEnv(t, func(p *session.ProviderConfig) { p.HeaderName = "Remote-Jwt\r\nX" })

	headers := http.Header{}
	headers.Set("Remote-Jwt", e.proxy.Token(t, "0001"))
	headers.Set(proxytest.Header, e.proxy.Token(t, "0001"))

	if rec := e.open(t, "10.0.0.5:40000", "", headers); rec.Code < http.StatusBadRequest {
		t.Errorf("sign-in through the old provider = %d, want a refusal", rec.Code)
	}

	const want = `"Remote-Jwt\r\nX"`

	got := decodeProvider(t, e.adminDo(t, http.MethodGet, "/api/server/sign-in-providers/iap", ""))
	if !strings.Contains(got.Damage, want) {
		t.Errorf("damage = %q, want the name %s", got.Damage, want)
	}

	entries := e.serverEntries(t)
	if !slices.ContainsFunc(entries, func(a audit.Entry) bool {
		return strings.HasPrefix(a.Reason, "a stored sign-in provider is damaged") && strings.Contains(a.Reason, want)
	}) {
		t.Errorf("no audit entry of the damage names the header %s", want)
	}
}

// TestADamagedProviderIsNoSignInPath proves that a provider that decodes, and
// that the rules refuse, does not count as a way to sign in: with the password
// sign-in off, the server refuses to disable the last sound provider.
func TestADamagedProviderIsNoSignInPath(t *testing.T) {
	t.Parallel()

	for name, edit := range map[string]func(*session.ProviderConfig){
		"unreadable proxies":          unreadableProxies,
		"proxies with each address":   func(p *session.ProviderConfig) { p.HeaderTrustedProxies = wideProxies() },
		"a header name of an old row": func(p *session.ProviderConfig) { p.HeaderName = "Remote-Jwt" },
		"no proxies":                  func(p *session.ProviderConfig) { p.HeaderTrustedProxies = nil },
		"a mode that does not exist":  func(p *session.ProviderConfig) { p.Mode = "plain" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			damage := new(func(*session.ProviderConfig))
			e := newLockoutEnvWith(t, func(s *sqlite.Store) session.ProviderConfigStore {
				return damagedFullStore{Store: s, view: damagedStore{ProviderConfigStore: s, edit: damage}}
			}, "beta")
			_, sess := e.signInSession(t, e.beta, "beta")
			e.ensureRole(t, sess)
			e.casTrust.proxy = proxytest.New(t, e.clock.Now)

			rec := e.sendWithSession(t, http.MethodPost, sess, "/api/server/sign-in-providers",
				headerBody(e.casTrust.proxy.KeyURL(), `["10.0.0.5"]`))
			if rec.Code != http.StatusCreated {
				t.Fatalf("create iap = %d %s, want 201", rec.Code, rec.Body.String())
			}

			e.setPasswordSignIn(t, "false")

			*damage = edit

			got := decodeProvider(t, e.adminDo(t, http.MethodGet, "/api/server/sign-in-providers/iap", ""))
			if got.Damage == "" {
				t.Error("the API shows no damage")
			}

			rec = e.sendWithSession(t, http.MethodPatch, sess, "/api/server/sign-in-providers/beta",
				`{"version":1,"enabled":false}`)
			if rec.Code != http.StatusConflict {
				t.Errorf("disable of the last sound provider = %d %s, want 409", rec.Code, rec.Body.String())
			}
		})
	}
}

// wideProxies returns a list of proxies that the rules refuse.
func wideProxies() []netip.Prefix {
	return []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}
}

// damagedFullStore is a store with the provider reads of view.
type damagedFullStore struct {
	*sqlite.Store

	view damagedStore
}

func (s damagedFullStore) GetProviderConfig(ctx context.Context, id string) (session.ProviderConfig, error) {
	return s.view.GetProviderConfig(ctx, id)
}

func (s damagedFullStore) ListProviderConfigs(ctx context.Context) ([]session.ProviderConfig, error) {
	return s.view.ListProviderConfigs(ctx)
}

// TestADamageReportHoldsNoOtherRequest proves that the server writes its report
// after another request can read the providers again, so that a slow log or audit
// log does not hold the requests that wait.
func TestADamageReportHoldsNoOtherRequest(t *testing.T) {
	t.Parallel()

	e := newDamagedEnv(t, unreadableProxies)

	var free []bool

	e.handler.WatchDamageReports(func(f bool) { free = append(free, f) })
	e.open(t, strangerConn, "", http.Header{})

	if !slices.Equal(free, []bool{true}) {
		t.Errorf("reports while another request can read the providers = %v, want one, true", free)
	}
}

// hangingStore is a store whose list of the providers blocks until release is
// closed. The clock moves by the time limit of a read, as in a read that runs
// into it. The read then fails.
type hangingStore struct {
	session.ProviderConfigStore

	started chan struct{}
	release chan struct{}
	clock   func()
	on      *atomic.Bool
	reads   *atomic.Int64
}

func (s hangingStore) ListProviderConfigs(ctx context.Context) ([]session.ProviderConfig, error) {
	if !s.on.Load() {
		return s.ProviderConfigStore.ListProviderConfigs(ctx)
	}

	if s.reads.Add(1) == 1 {
		close(s.started)
	}

	<-s.release
	s.clock()

	return nil, errStepProvidersDown
}

// TestRequestsShareOneFirstRead proves that requests that wait for the first
// read of the providers do not queue: one that ends stops its wait, and the
// others take the answer of the read that ran, not one read for each request.
func TestRequestsShareOneFirstRead(t *testing.T) {
	t.Parallel()

	var move func()

	store := hangingStore{
		ProviderConfigStore: nil, started: make(chan struct{}), release: make(chan struct{}),
		clock: func() { move() }, on: &atomic.Bool{}, reads: &atomic.Int64{},
	}
	e := newProviderEnvStore(t, nil, func(s *sqlite.Store) session.ProviderConfigStore {
		store.ProviderConfigStore = s

		return store
	})
	move = func() { e.clock.Add(2 * time.Second) }

	store.on.Store(true)

	served := e.handler.RemoveUntrustedHeaders(http.NotFoundHandler())
	send := func(ctx context.Context) int {
		rec := httptest.NewRecorder()
		served.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/user", http.NoBody))

		return rec.Code
	}

	const waiting = 6

	codes := make(chan int, waiting)

	for range waiting {
		go func() { codes <- send(t.Context()) }()
	}

	<-store.started

	// The read still runs. A request that has ended does not wait for it.
	ended, cancel := context.WithCancel(t.Context())
	cancel()

	if code := send(ended); code != http.StatusServiceUnavailable {
		t.Errorf("request that ended = %d, want 503", code)
	}

	close(store.release)

	for range waiting {
		if code := <-codes; code != http.StatusServiceUnavailable {
			t.Errorf("request that waited = %d, want 503", code)
		}
	}

	if n := store.reads.Load(); n != 1 {
		t.Errorf("%d waiting requests made %d reads, want 1", waiting, n)
	}
}
