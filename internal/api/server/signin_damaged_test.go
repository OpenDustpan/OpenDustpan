package server_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/proxytest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/session"
)

// damagedStore shows the stored provider iap as a store shows a row whose list
// of proxies does not decode. The name of its header is damaged too.
type damagedStore struct {
	session.ProviderConfigStore

	on *bool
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
	if *s.on && p.ID == "iap" {
		p.HeaderName, p.HeaderTrustedProxies = "X-Other", nil
		p.Unreadable = []string{session.SettingTrustedProxies}
	}

	return p
}

// newDamagedEnv is newHeaderEnv with the provider iap damaged after its
// creation, and a second header provider, edge, that is sound and reads the
// header X-Edge from the proxy 10.0.0.7.
func newDamagedEnv(t *testing.T) headerEnv {
	t.Helper()

	on := new(bool)
	e := newHeaderEnvOn(t, newProviderEnvStore(t, nil, func(s *sqlite.Store) session.ProviderConfigStore {
		return damagedStore{ProviderConfigStore: s, on: on}
	}))

	body := strings.NewReplacer(`"id":"iap"`, `"id":"edge"`, proxytest.Header, "X-Edge").
		Replace(headerBody(e.proxy.KeyURL(), `["10.0.0.7"]`))
	if rec := e.adminDo(t, http.MethodPost, "/api/server/sign-in-providers", body); rec.Code != http.StatusCreated {
		t.Fatalf("create edge = %d %s, want 201", rec.Code, rec.Body.String())
	}

	*on = true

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

	e := newDamagedEnv(t)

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

	e := newDamagedEnv(t)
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

// TestADamagedProviderIsVisible proves that the API marks the damaged provider,
// that the server writes one audit entry for it and not one for each request,
// and that an administrator can delete it.
func TestADamagedProviderIsVisible(t *testing.T) {
	t.Parallel()

	e := newDamagedEnv(t)

	for range 3 {
		e.open(t, strangerConn, "", http.Header{})
		e.clock.Add(11 * time.Second)
	}

	reports := 0

	entries := e.serverEntries(t)
	for i := range entries {
		if strings.HasPrefix(entries[i].Reason, "a stored sign-in provider is damaged") {
			reports++

			if !strings.Contains(entries[i].Reason, "iap: ") || strings.Contains(entries[i].Reason, "edge") {
				t.Errorf("audit reason = %q, want iap only", entries[i].Reason)
			}
		}
	}

	if reports != 1 {
		t.Errorf("the audit log has %d entries for the damaged provider, want 1", reports)
	}

	got := decodeProvider(t, e.adminDo(t, http.MethodGet, "/api/server/sign-in-providers/iap", ""))
	if !slices.Equal(got.Unreadable, []string{"header.trustedProxies"}) {
		t.Errorf("unreadable = %v, want header.trustedProxies", got.Unreadable)
	}

	rec := e.adminDo(t, http.MethodDelete, "/api/server/sign-in-providers/iap", "")
	if rec.Code != http.StatusNoContent {
		t.Errorf("delete of the damaged provider = %d %s, want 204", rec.Code, rec.Body.String())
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
