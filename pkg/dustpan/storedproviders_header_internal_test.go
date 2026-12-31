package dustpan

import (
	"errors"
	"net/netip"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/proxytest"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// headerNow is the fixed time of the tests of the header providers.
func headerNow() time.Time {
	return time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
}

// headerInput is a new provider "iap" over the keys at keyURL.
func headerInput(keyURL string) session.ProviderInput {
	in := casInput("")
	in.ID, in.Mode, in.DisplayName, in.CASSubjectAttribute = "iap", session.ModeHeader, "IAP", ""
	in.HeaderName, in.HeaderIssuer, in.HeaderAudience = proxytest.Header, proxytest.Issuer, proxytest.Audience
	in.HeaderKeyURL = keyURL
	in.HeaderTrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.5/32")}

	return in
}

// headerLookup returns a lookup of the stored providers of f that can reach the
// key server of proxy when loopback is true.
func headerLookup(f storedFixture, proxy *proxytest.Proxy, loopback bool) *storedProviders {
	return newStoredProviders(&storedProvidersConfig{
		Admin: f.admin, HTTPClient: nil, TLS: tlspolicy.Policy{}, Now: headerNow, Tickets: f.lookup.tickets,
		RootCAs: proxy.RootCAs(), Base: "https://dustpan.example", Loopback: loopback,
		CASAllowed: nil, HeaderAllowed: nil,
	})
}

// headerSignIn signs the person 0001 in through the lookup, from the address
// peer.
func headerSignIn(
	t *testing.T, lookup *storedProviders, proxy *proxytest.Proxy, peer string,
) (session.Assertion, error) {
	t.Helper()

	p, ok, err := lookup.Provider(t.Context(), "iap")
	if err != nil || !ok || p.Method != nil || p.Header == nil {
		t.Fatalf("lookup = %+v, %t, %v; want a provider with a header method only", p, ok, err)
	}

	addr := netip.MustParseAddr(peer)

	return p.Header.FromRequest(t.Context(), session.RequestFacts{
		ReceivedAt: headerNow(), Headers: map[string][]string{proxytest.Header: {proxy.Token(t, "0001")}},
		ProviderID: "iap", ClientChain: nil, Peer: addr, Client: addr,
	})
}

// TestStoredProvidersHeader proves that the lookup makes a method of a trusted
// header for a stored provider in the header mode, that the method stays until
// a change, and that a change of the proxy list applies at the next sign-in.
func TestStoredProvidersHeader(t *testing.T) {
	t.Parallel()

	f := newStoredFixture(t)
	proxy := proxytest.New(t, headerNow)

	if _, err := f.admin.Create(t.Context(), adminEntry(), headerInput(proxy.KeyURL()), allowReach); err != nil {
		t.Fatalf("create: %v", err)
	}

	lookup := headerLookup(f, proxy, true)

	for range 2 {
		a, err := headerSignIn(t, lookup, proxy, "10.0.0.5")
		if err != nil || a.Subject != "0001" || a.Method != session.MethodHeader {
			t.Fatalf("sign-in = %+v, %v; want the subject 0001", a, err)
		}
	}

	if n := proxy.KeyReads(); n != 1 {
		t.Fatalf("two sign-ins read the keys %d times, want 1: the method must stay", n)
	}

	var c session.ProviderChange

	list := []netip.Prefix{netip.MustParsePrefix("10.0.0.6/32")}
	c.Version, c.HeaderTrustedProxies = 1, &list

	if _, _, err := f.admin.Update(t.Context(), adminEntry(), "iap", c, allowReach); err != nil {
		t.Fatalf("update: %v", err)
	}

	if _, err := headerSignIn(t, lookup, proxy, "10.0.0.5"); !errors.Is(err, session.ErrUntrustedSource) {
		t.Fatalf("sign-in from a removed proxy = %v, want ErrUntrustedSource", err)
	}
}

// TestStoredProvidersHeaderEgress proves that the read of the keys goes through
// the egress rules: with no test option, a key server on a loopback address
// gets no request. The error does not tell a refused address from a host that
// does not answer, so the count of the requests is the proof.
func TestStoredProvidersHeaderEgress(t *testing.T) {
	t.Parallel()

	f := newStoredFixture(t)
	proxy := proxytest.New(t, headerNow)

	if _, err := f.admin.Create(t.Context(), adminEntry(), headerInput(proxy.KeyURL()), allowReach); err != nil {
		t.Fatalf("create: %v", err)
	}

	_, err := headerSignIn(t, headerLookup(f, proxy, false), proxy, "10.0.0.5")
	if !errors.Is(err, session.ErrMethodUnavailable) {
		t.Fatalf("sign-in with keys on a loopback address = %v, want a refusal", err)
	}

	if n := proxy.KeyReads(); n != 0 {
		t.Fatalf("the key server got %d requests, want 0", n)
	}
}

// TestStoredProvidersHeaderAllowedRanges proves that an allowed range of the
// trusted-header key URL opens only a private-network address inside it, and
// that it does not open a CAS server URL.
func TestStoredProvidersHeaderAllowedRanges(t *testing.T) {
	t.Parallel()

	f := newStoredFixture(t)
	lookup := newStoredProviders(&storedProvidersConfig{
		Admin: f.admin, HTTPClient: nil, TLS: tlspolicy.Policy{}, Now: headerNow, Tickets: f.lookup.tickets,
		RootCAs: nil, Base: "https://dustpan.example", Loopback: false,
		CASAllowed: nil, HeaderAllowed: []netip.Prefix{netip.MustParsePrefix("10.20.0.0/16")},
	})

	if err := lookup.headerRules.CheckAddr(netip.MustParseAddr("10.20.0.5")); err != nil {
		t.Fatalf("the rules of the key URL refuse 10.20.0.5: %v", err)
	}

	for _, addr := range []string{"10.21.0.5", "127.0.0.1", "169.254.169.254", "fd00:ec2::254"} {
		if err := lookup.headerRules.CheckAddr(netip.MustParseAddr(addr)); !errors.Is(err, egress.ErrRefused) {
			t.Errorf("the rules of the key URL answer %v for %s, want a refusal", err, addr)
		}
	}

	if err := lookup.casRules.CheckAddr(netip.MustParseAddr("10.20.0.5")); !errors.Is(err, egress.ErrRefused) {
		t.Errorf("the rules of the CAS server answer %v for 10.20.0.5, want a refusal", err)
	}
}

// TestStoredProvidersHeaderHasNoCASRanges proves that an allowed range of the CAS
// servers does not open the read of the keys of a trusted header.
func TestStoredProvidersHeaderHasNoCASRanges(t *testing.T) {
	t.Parallel()

	f := newStoredFixture(t)
	lookup := newStoredProviders(&storedProvidersConfig{
		Admin: f.admin, HTTPClient: nil, TLS: tlspolicy.Policy{}, Now: headerNow, Tickets: f.lookup.tickets,
		RootCAs: nil, Base: "https://dustpan.example", Loopback: false,
		CASAllowed: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, HeaderAllowed: nil,
	})

	addr := netip.MustParseAddr("10.1.2.3")
	if err := lookup.casRules.CheckAddr(addr); err != nil {
		t.Fatalf("the rules of the CAS servers refuse %s: %v", addr, err)
	}

	if err := lookup.headerRules.CheckAddr(addr); !errors.Is(err, egress.ErrRefused) {
		t.Fatalf("the rules of the key URL answer %v for %s, want a refusal", err, addr)
	}
}

// closingHeader is a method of a trusted header that records Close.
type closingHeader struct {
	session.RequestMethod

	closed bool
}

func (m *closingHeader) Close() { m.closed = true }

// TestStoredProvidersCloseADroppedHeaderMethod proves that the lookup closes the
// idle connections of a method of a trusted header that it drops.
func TestStoredProvidersCloseADroppedHeaderMethod(t *testing.T) {
	t.Parallel()

	f := newStoredFixture(t)
	old := &closingHeader{RequestMethod: nil, closed: false}

	var cached cachedProvider

	cached.provider.Header = old
	f.lookup.cache["gone"] = cached

	if _, ok, err := f.lookup.Provider(t.Context(), "gone"); err != nil || ok || !old.closed {
		t.Fatalf("lookup of a deleted provider = %t, %v, closed %t; want the method closed", ok, err, old.closed)
	}
}

// TestSameSettingsComparesTheHeader proves that a change of each setting of a
// trusted header drops the method of the old settings.
func TestSameSettingsComparesTheHeader(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(*session.ProviderConfig){
		"preset":    func(p *session.ProviderConfig) { p.HeaderPreset = "x" },
		"name":      func(p *session.ProviderConfig) { p.HeaderName = "x" },
		"issuer":    func(p *session.ProviderConfig) { p.HeaderIssuer = "x" },
		"audience":  func(p *session.ProviderConfig) { p.HeaderAudience = "x" },
		"key URL":   func(p *session.ProviderConfig) { p.HeaderKeyURL = "x" },
		"signer":    func(p *session.ProviderConfig) { p.HeaderSignerARN = "x" },
		"client ID": func(p *session.ProviderConfig) { p.HeaderClientID = "x" },
		"proxies": func(p *session.ProviderConfig) {
			p.HeaderTrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.6/32")}
		},
	} {
		var a, b session.ProviderConfig

		change(&b)

		if !sameSettings(&a, &a) || sameSettings(&a, &b) {
			t.Errorf("%s: a change of the setting is not seen", name)
		}
	}
}

// TestStoredHeaderProviderIsValidatedAtTheBuild sends a stored load balancer in
// the standard partition with another key URL straight to the build, as a restore
// could leave it. The control has the key URL of its region.
func TestStoredHeaderProviderIsValidatedAtTheBuild(t *testing.T) {
	t.Parallel()

	f := newStoredFixture(t)

	for keyURL, want := range map[string]error{
		"https://public-keys.auth.elb.us-east-1.amazonaws.com/": nil,
		"https://evil.example/":                                 session.ErrInvalidProvider,
	} {
		in := headerInput(keyURL)

		var p session.ProviderConfig

		p.CreatedAt, p.UpdatedAt, p.Version, p.Enabled = headerNow(), headerNow(), 1, true
		p.ID, p.Mode, p.DisplayName = "alb", session.ModeHeader, "ALB"
		p.HeaderPreset, p.HeaderName, p.HeaderIssuer = session.HeaderPresetAWSALB, "X-Amzn-Oidc-Data", in.HeaderIssuer
		p.HeaderSignerARN = "arn:aws:elasticloadbalancing:us-east-1:111122223333:loadbalancer/app/web/0123456789abcdef"
		p.HeaderKeyURL, p.HeaderClientID, p.HeaderTrustedProxies = keyURL, "client", in.HeaderTrustedProxies

		if _, err := f.lookup.build(t.Context(), &p); !errors.Is(err, want) {
			t.Errorf("build with the key URL %s = %v, want %v", keyURL, err, want)
		}
	}
}
