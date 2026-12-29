package dustpan

import (
	"bytes"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/castest"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// casInput is a new CAS provider "campus" over the server at serverURL.
func casInput(serverURL string) session.ProviderInput {
	return session.ProviderInput{
		ID: "campus", Mode: session.ModeCAS, Issuer: "", DisplayName: "Campus", ClientID: "", ClientSecret: "",
		Scopes: nil, AutoCreate: true, Enabled: true, OAuth: session.OAuthSettings{
			AuthorizationURL: "", TokenURL: "", UserinfoURL: "", NameClaim: "", UsernameClaim: "", EmailClaim: "",
		},
		CASServerURL: serverURL, CASSubjectAttribute: "employeeNumber",
		HeaderPreset: "", HeaderName: "", HeaderIssuer: "", HeaderAudience: "",
		HeaderKeyURL: "", HeaderSignerARN: "", HeaderClientID: "", HeaderTrustedProxies: nil,
	}
}

// casLookup returns a lookup of the stored providers of f that can reach srv
// when loopback is true.
func casLookup(f storedFixture, srv *castest.Server, loopback bool) *storedProviders {
	return newStoredProviders(&storedProvidersConfig{
		Admin: f.admin, HTTPClient: nil, TLS: tlspolicy.Policy{}, Now: time.Now, Tickets: f.lookup.tickets,
		RootCAs: srv.RootCAs(), Base: "https://dustpan.example", Loopback: loopback, CASAllowed: nil,
	})
}

// casSignIn signs a person in at srv through the lookup and returns the
// result of the method.
func casSignIn(t *testing.T, lookup *storedProviders, srv *castest.Server) (session.Assertion, error) {
	t.Helper()

	p, ok, err := lookup.Provider(t.Context(), "campus")
	if err != nil || !ok {
		t.Fatalf("lookup = %t, %v; want the CAS provider", ok, err)
	}

	redirect, err := p.Method.Begin(t.Context(), session.BeginInput{
		ProviderID: "campus", State: "state-of-the-test-1234", Fresh: false,
	})
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	login, err := url.Parse(redirect.URL)
	if err != nil {
		t.Fatalf("login URL: %v", err)
	}

	service := login.Query().Get("service")
	if !strings.HasPrefix(service, "https://dustpan.example/api/server/sign-in/campus/callback") {
		t.Fatalf("service URL = %q, want the callback under the public URL", service)
	}

	ticket := srv.Issue(service, false, castest.Person{
		AuthTime: time.Time{}, Attributes: map[string][]string{"employeeNumber": {"0001"}}, User: "alice",
	}, castest.AnswerSuccess)

	return p.Method.Finish(t.Context(), session.Callback{
		State: "state-of-the-test-1234", Code: "", Ticket: ticket, ProviderError: "", SAMLResponse: nil,
		Pending: &redirect.Pending,
	})
}

// TestStoredProvidersCAS proves that the lookup makes a CAS method for a
// stored provider in the cas mode, with no client secret, that the subject is
// the named attribute, and that the method stays until a change.
func TestStoredProvidersCAS(t *testing.T) {
	t.Parallel()

	f := newStoredFixture(t)
	srv := castest.New(t, castest.Config{Now: time.Now, RedirectTo: "", SlowFor: 0})

	if _, err := f.admin.Create(t.Context(), adminEntry(), casInput(srv.URL()), allowReach); err != nil {
		t.Fatalf("create: %v", err)
	}

	lookup := casLookup(f, srv, true)

	a, err := casSignIn(t, lookup, srv)
	if err != nil || a.Subject != "0001" {
		t.Fatalf("sign-in = %+v, %v; want the subject 0001", a, err)
	}

	first, _, err := lookup.Provider(t.Context(), "campus")
	if err != nil || first.Method.Kind() != session.MethodCAS {
		t.Fatalf("lookup = %+v, %v; want a CAS method", first, err)
	}

	again, _, err := lookup.Provider(t.Context(), "campus")
	if err != nil || again.Method != first.Method {
		t.Fatalf("a second lookup of the same version made a new method (%v)", err)
	}
}

// TestStoredProvidersCASEgress proves that the requests to a stored CAS server
// go through the egress rules: with no test option, a server on a loopback
// address gets no request.
func TestStoredProvidersCASEgress(t *testing.T) {
	t.Parallel()

	f := newStoredFixture(t)
	srv := castest.New(t, castest.Config{Now: time.Now, RedirectTo: "", SlowFor: 0})

	if _, err := f.admin.Create(t.Context(), adminEntry(), casInput(srv.URL()), allowReach); err != nil {
		t.Fatalf("create: %v", err)
	}

	got, ok, err := casLookup(f, srv, false).Provider(t.Context(), "campus")
	if !errors.Is(err, egress.ErrRefused) || !errors.Is(err, session.ErrMethodUnavailable) || ok || got.Method != nil {
		t.Fatalf("lookup of a loopback CAS server = %+v, %t, %v; want a refusal that the provider is not "+
			"available", got, ok, err)
	}

	if n := srv.Validations(); n != 0 {
		t.Fatalf("the CAS server got %d requests, want 0", n)
	}
}

// TestProviderServiceRefusesACASServerOnLoopback proves that the provider service
// of a server with no test option stores no CAS server on a loopback address.
func TestProviderServiceRefusesACASServerOnLoopback(t *testing.T) {
	t.Parallel()

	var stores providerStores

	newStoredFixtureWith(t, func(st providerStores) providerStores {
		stores = st

		return st
	})

	wrapper, err := secret.NewBuiltinWrapper([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("key wrapper: %v", err)
	}

	cfg := defaultSettings()
	cfg.secretWrapper, cfg.now = wrapper, time.Now

	admin, err := newProviderAdmin(cfg, stores, "https://dustpan.example")
	if err != nil {
		t.Fatalf("provider admin: %v", err)
	}

	_, err = admin.Create(t.Context(), adminEntry(), casInput("https://127.0.0.1/cas"), allowReach)
	if !errors.Is(err, session.ErrInvalidProvider) || !errors.Is(err, egress.ErrRefused) {
		t.Fatalf("create = %v, want ErrInvalidProvider for the loopback address", err)
	}
}

// TestStoredProvidersCASNeedsTickets proves that a server whose store keeps no
// used tickets makes no CAS method.
func TestStoredProvidersCASNeedsTickets(t *testing.T) {
	t.Parallel()

	f := newStoredFixture(t)
	f.lookup.tickets = nil

	in := casInput("https://cas.example/cas")
	if _, err := f.admin.Create(t.Context(), adminEntry(), in, allowReach); err != nil {
		t.Fatalf("create: %v", err)
	}

	if got, ok, err := f.lookup.Provider(t.Context(), "campus"); err == nil || ok || got.Method != nil {
		t.Fatalf("lookup with no ticket store = %+v, %t, %v; want an error", got, ok, err)
	}
}

// closingMethod is a method that records Close.
type closingMethod struct {
	session.RedirectMethod

	closed bool
}

func (m *closingMethod) Close() { m.closed = true }

// TestStoredProvidersCloseADroppedMethod proves that the lookup closes the
// idle connections of a method that it drops.
func TestStoredProvidersCloseADroppedMethod(t *testing.T) {
	t.Parallel()

	f := newStoredFixture(t)
	old := &closingMethod{RedirectMethod: nil, closed: false}

	in := casInput("https://cas.example/cas")
	if _, err := f.admin.Create(t.Context(), adminEntry(), in, allowReach); err != nil {
		t.Fatalf("create: %v", err)
	}

	var cached cachedProvider

	cached.provider.Method = old
	f.lookup.cache["campus"] = cached

	if _, ok, err := f.lookup.Provider(t.Context(), "campus"); err != nil || !ok || !old.closed {
		t.Fatalf("lookup = %t, %v, closed %t; want a new method and the old one closed", ok, err, old.closed)
	}

	gone := &closingMethod{RedirectMethod: nil, closed: false}
	cached.provider.Method = gone
	f.lookup.cache["gone"] = cached

	if _, ok, err := f.lookup.Provider(t.Context(), "gone"); err != nil || ok || !gone.closed {
		t.Fatalf("lookup of a deleted provider = %t, %v, closed %t; want the method closed", ok, err, gone.closed)
	}
}

// TestPruneUsedTicketsOnce proves that the schedule of the sign-in requests
// deletes the used CAS tickets that expired, and keeps the others.
func TestPruneUsedTicketsOnce(t *testing.T) {
	t.Parallel()

	f := newStoredFixture(t)
	log := &bytes.Buffer{}
	srv := sweepChainServer(t, log, nil, nil, nil)
	srv.usedTickets, srv.now = f.lookup.tickets, time.Now

	store, ok := f.lookup.tickets.TicketStore.(session.Store)
	if !ok {
		t.Fatal("the ticket store keeps no sessions")
	}

	sessions, err := session.NewSessions(session.SessionsConfig{
		Store: store, Providers: nil, Inactivity: nil, Now: time.Now,
	})
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}

	srv.signInRequests = sessions

	at := srv.now()
	for name, until := range map[string]time.Time{"old": at, "live": at.Add(time.Hour)} {
		err = f.lookup.tickets.UseTicket(
			t.Context(),
			"campus",
			session.DigestOfTicket(name),
			at.Add(-time.Hour),
			until,
		)
		if err != nil {
			t.Fatalf("use the ticket %s: %v", name, err)
		}
	}

	srv.pruneSignInRequestsOnce(t.Context())

	if !strings.Contains(log.String(), "tickets=1") {
		t.Fatalf("log = %q, want a prune of 1 ticket", log.String())
	}

	err = f.lookup.tickets.UseTicket(t.Context(), "campus", session.DigestOfTicket("live"), at, at.Add(time.Hour))
	if !errors.Is(err, session.ErrReplay) {
		t.Fatalf("second use of the live ticket = %v, want ErrReplay", err)
	}
}
