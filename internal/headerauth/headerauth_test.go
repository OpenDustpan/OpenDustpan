package headerauth_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/headerauth"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/session/sessiontest"
)

// errStoreDown is the error of a provider state that cannot be read.
var errStoreDown = errors.New("store down")

// Layer 1, the peer: Strip removes each header of the method from a request
// whose TCP peer is not in the proxy list, also when a forwarded header
// names a trusted proxy.
func TestStripRemovesForgedHeadersOfAnUntrustedPeer(t *testing.T) {
	t.Parallel()

	rules := []headerauth.Rule{{ProviderID: providerID, Header: "X-Auth-Token", TrustedProxies: proxies()}}

	tests := []struct {
		header     http.Header
		name       string
		remoteAddr string
		refused    bool
	}{
		{
			name: "a forged token from an untrusted peer", remoteAddr: "192.0.2.7:4000", refused: true,
			header: http.Header{"X-Auth-Token": {"a.b.c"}, "X-Forwarded-For": {"10.0.0.5"}},
		},
		{
			name: "two values", remoteAddr: "192.0.2.7:4000", refused: true,
			header: http.Header{"X-Auth-Token": {"a.b.c", "d.e.f"}},
		},
		{
			name: "a name that is not canonical", remoteAddr: "192.0.2.7:4000", refused: true,
			header: http.Header{"x-auth-token": {"a.b.c"}, "X-AUTH-TOKEN": {"a.b.c"}},
		},
		{
			name: "an underscore for a hyphen", remoteAddr: "192.0.2.7:4000", refused: true,
			header: http.Header{"X_Auth_Token": {"a.b.c"}, "x_auth-token": {"a.b.c"}},
		},
		{
			name: "a peer in the client address proxies only", remoteAddr: "10.1.0.9:4000", refused: true,
			header: http.Header{"X-Auth-Token": {"admin"}},
		},
		{
			name: "an IPv4-mapped trusted peer keeps its headers", remoteAddr: "[::ffff:10.0.0.5]:4000",
			refused: false, header: http.Header{"X-Auth-Token": {"carol"}},
		},
		{
			name: "a trusted peer keeps its headers", remoteAddr: "10.0.0.5:4000", refused: false,
			header: http.Header{"X-Auth-Token": {"carol"}},
		},
		{
			name: "no header of the method", remoteAddr: "192.0.2.7:4000", refused: false,
			header: http.Header{"Accept": {"*/*"}},
		},
		{
			name: "a remote address with no address", remoteAddr: "pipe", refused: true,
			header: http.Header{"X-Auth-Token": {"admin"}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
			r.RemoteAddr = tc.remoteAddr
			r.Header = tc.header.Clone()

			got := headerauth.Strip(r, headerauth.PeerOf(r), rules)
			if (len(got) == 1 && got[0] == providerID) != tc.refused || len(got) > 1 {
				t.Fatalf("Strip() = %v, want a removal: %v", got, tc.refused)
			}

			if tc.refused {
				checkStripped(t, r.Header)
			} else if len(r.Header) != len(tc.header) {
				t.Fatalf("Strip removed headers of a trusted peer: %v", r.Header)
			}
		})
	}
}

// TestStripSharesAHeaderBetweenProviders proves that Strip keeps a header from
// the proxy of one provider when another provider reads the same header, and
// names each provider when it removes the header.
func TestStripSharesAHeaderBetweenProviders(t *testing.T) {
	t.Parallel()

	rules := []headerauth.Rule{
		{
			ProviderID:     "one",
			Header:         "X-Auth-Token",
			TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.5/32")},
		},
		{ProviderID: "other", Header: "X-Other", TrustedProxies: proxies()},
		{
			ProviderID:     "two",
			Header:         "x-auth-token",
			TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.9.0.0/16")},
		},
	}

	for peer, want := range map[string][]string{
		"10.0.0.5": nil, "10.9.0.1": nil, "192.0.2.7": {"one", "two"},
	} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		r.Header.Set("X-Auth-Token", "a.b.c")
		r.Header.Set("Accept", "*/*")

		got := headerauth.Strip(r, netip.MustParseAddr(peer), rules)
		if !slices.Equal(got, want) || (r.Header.Get("X-Auth-Token") == "") != (want != nil) ||
			r.Header.Get("Accept") == "" {
			t.Errorf("%s: Strip = %v with the headers %v left, want %v", peer, got, r.Header, want)
		}
	}
}

// checkStripped fails when a header of the method stays in got after a
// refusal.
func checkStripped(t *testing.T, got http.Header) {
	t.Helper()

	for name := range got {
		if strings.EqualFold(strings.ReplaceAll(name, "_", "-"), "X-Auth-Token") {
			t.Fatalf("the header %q stays after Strip", name)
		}
	}
}

// requestFacts returns the facts of r that the HTTP adapter builds: the
// peer, the client address, and only the headers that the method names,
// with canonical names.
func requestFacts(r *http.Request, m *headerauth.Method) session.RequestFacts {
	headers := make(map[string][]string)

	for _, h := range m.Headers() {
		if v, ok := r.Header[http.CanonicalHeaderKey(h)]; ok {
			headers[h] = slices.Clone(v)
		}
	}

	return session.RequestFacts{
		ReceivedAt: fixedNow(), Headers: headers, ProviderID: providerID, ClientChain: nil,
		Peer: headerauth.PeerOf(r), Client: netip.MustParseAddr("198.51.100.20"),
	}
}

// TestStripIgnoresANameOutsideASCII proves that a rule whose name folds to the
// name of another header neither removes that header nor makes a peer trusted.
func TestStripIgnoresANameOutsideASCII(t *testing.T) {
	t.Parallel()

	peer := netip.MustParseAddr("203.0.113.9")
	everyone := []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}

	for _, name := range []string{"\u017fecret-Key", "Secret-\u212aey"} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		r.Header.Set("Secret-Key", "s")

		folded := headerauth.Rule{Header: name, ProviderID: "folded", TrustedProxies: nil}
		if got := headerauth.Strip(
			r,
			peer,
			[]headerauth.Rule{folded},
		); got != nil ||
			r.Header.Get("Secret-Key") != "s" {
			t.Errorf("%q: removed for %v, headers = %v, want no change", name, got, r.Header)
		}

		folded.TrustedProxies = everyone
		sound := headerauth.Rule{Header: "Secret-Key", ProviderID: "sound", TrustedProxies: nil}

		got := headerauth.Strip(r, peer, []headerauth.Rule{sound, folded})
		if !slices.Equal(got, []string{"sound"}) || r.Header.Get("Secret-Key") != "" {
			t.Errorf("%q: removed for %v, headers = %v, want the header of sound removed", name, got, r.Header)
		}
	}
}

// Layer 5, fail closed: an empty proxy list turns the provider off and
// strips the headers of every peer.
func TestAnEmptyProxyListTurnsTheProviderOff(t *testing.T) {
	t.Parallel()

	cfg := offlineConfig()
	cfg.TrustedProxies = nil
	m := newMethod(t, cfg)

	f := facts(map[string][]string{"X-Auth-Token": {"a.b.c"}})

	if _, err := m.FromRequest(t.Context(), f); !errors.Is(err, session.ErrProviderDisabled) {
		t.Fatalf("FromRequest() = %v, want %v", err, session.ErrProviderDisabled)
	}

	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
	r.RemoteAddr = "10.0.0.5:4000"
	r.Header.Set("X-Auth-Token", "a.b.c")

	rules := []headerauth.Rule{{ProviderID: providerID, Header: "X-Auth-Token", TrustedProxies: nil}}
	if len(headerauth.Strip(r, headerauth.PeerOf(r), rules)) != 1 || r.Header.Get("X-Auth-Token") != "" {
		t.Fatal("Strip kept the user header with an empty proxy list")
	}
}

// Layer 5, fail closed: a provider state that cannot be read refuses the
// sign-in.
func TestAnUnreadableProviderStateIsErrMethodUnavailable(t *testing.T) {
	t.Parallel()

	cfg := offlineConfig()
	cfg.Enabled = func(_ context.Context) (bool, error) { return true, errStoreDown }
	m := newMethod(t, cfg)

	f := facts(map[string][]string{"X-Auth-Token": {"a.b.c"}})

	if _, err := m.FromRequest(t.Context(), f); !errors.Is(err, session.ErrMethodUnavailable) {
		t.Fatalf("FromRequest() = %v, want %v", err, session.ErrMethodUnavailable)
	}
}

// Layer 1, the boundary of the configuration: New refuses a configuration
// that would weaken a layer.
func TestNewRefusesAConfigurationThatIsNotValid(t *testing.T) {
	t.Parallel()

	tests := map[string]headerauth.Config{}
	add := func(name string, edit func(c *headerauth.Config)) {
		c := offlineConfig()
		edit(&c)
		tests[name] = c
	}

	add("no provider ID", func(c *headerauth.Config) { c.ProviderID = "" })
	add("the local provider ID", func(c *headerauth.Config) { c.ProviderID = session.LocalProviderID })
	add("a reserved provider ID", func(c *headerauth.Config) { c.ProviderID = "housekeeping" })
	add("a /0 proxy range", func(c *headerauth.Config) {
		c.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}
	})
	add("a proxy range with host bits", func(c *headerauth.Config) {
		c.TrustedProxies = []netip.Prefix{netip.PrefixFrom(netip.MustParseAddr("10.0.0.5"), 24)}
	})
	add("an unknown mode", func(c *headerauth.Config) { c.Mode = "trust-me" })
	add("a header name with a colon", func(c *headerauth.Config) { c.UserHeader = "X-User:" })
	add("no client", func(c *headerauth.Config) { c.HTTPClient = nil })
	add("no audience", func(c *headerauth.Config) { c.JWT.Audience = "" })
	add("no issuer", func(c *headerauth.Config) { c.JWT.Issuer = "" })
	add("an http key URL", func(c *headerauth.Config) { c.JWT.KeyURL = "http://issuer.example.com/jwks" })
	add("a key URL with a user", func(c *headerauth.Config) {
		// The URL is built at run time, so that the file holds no literal
		// credential URL.
		u := url.URL{Scheme: "https", User: url.UserPassword("user", "pass"), Host: "issuer.example.com", Path: "/jwks"}
		c.JWT.KeyURL = u.String()
	})
	add(
		"a key URL with a query",
		func(c *headerauth.Config) { c.JWT.KeyURL = "https://issuer.example.com/?a=1" },
	)
	add("an unknown preset", func(c *headerauth.Config) { c.JWT.Preset = "okta" })
	add("ALB with no ARN", func(c *headerauth.Config) {
		c.JWT.Preset, c.JWT.Audience, c.JWT.KeyURL, c.JWT.Region = headerauth.PresetAWSALB, "", "", "us-east-1"
	})
	add("ALB with a region that is a path", func(c *headerauth.Config) {
		c.JWT.Preset, c.JWT.Audience, c.JWT.KeyURL = headerauth.PresetAWSALB, "", ""
		c.JWT.Region, c.JWT.SignerARN = "evil.example.com/x", albARN
	})
	add("Google IAP with a client ID", func(c *headerauth.Config) {
		c.JWT.Preset, c.JWT.KeyURL, c.JWT.ClientID = headerauth.PresetGoogleIAP, "", "app-client"
	})
	add("a custom issuer with a client ID", func(c *headerauth.Config) { c.JWT.ClientID = "app-client" })
	add("ALB with a client ID that has a control character", func(c *headerauth.Config) {
		c.JWT.Preset, c.JWT.Audience, c.JWT.KeyURL = headerauth.PresetAWSALB, "", ""
		c.JWT.Region, c.JWT.SignerARN, c.JWT.ClientID = "us-east-1", albARN, "app\nclient"
	})
	add("a groups claim with a space", func(c *headerauth.Config) { c.JWT.GroupsClaim = "my groups" })

	for name, cfg := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := headerauth.New(cfg); !errors.Is(err, headerauth.ErrConfig) {
				t.Fatalf("New() = %v, want %v", err, headerauth.ErrConfig)
			}
		})
	}
}

// Layer 2, encode or contain: ALBKeyURL refuses each key ID outside the
// allowlist, as if the check of the token had failed.
func TestALBKeyURLRefusesAKeyIDOutsideTheAllowlist(t *testing.T) {
	t.Parallel()

	const base = "https://public-keys.auth.elb.us-east-1.amazonaws.com/"

	for _, kid := range []string{
		"../x", "..", "a/b", "a\\b", "a.b", "a?b", "a#b", "%2e%2e", "a b", "a\x00", "", "@evil.example.com",
		"\u00e4", strings.Repeat("a", 129),
	} {
		if u, err := headerauth.ALBKeyURL(base, kid); !errors.Is(err, session.ErrMethodInput) || u != "" {
			t.Fatalf("ALBKeyURL(%q) = %q, %v, want %v", kid, u, err, session.ErrMethodInput)
		}
	}

	u, err := headerauth.ALBKeyURL(base, "3e2f-a1B9")
	if err != nil || u != base+"3e2f-a1B9" {
		t.Fatalf("ALBKeyURL() = %q, %v, want the key URL", u, err)
	}
}

// Layer 2: ParseALBKey accepts only one PEM block of a P-256 public key.
func TestParseALBKeyRefusesAnyOtherKey(t *testing.T) {
	t.Parallel()

	ecPEM := encodeKey(t, newSigner(t, es256).public).pem
	rsaPEM := encodeKey(t, newSigner(t, rs256).public).pem
	edPEM := encodeKey(t, newSigner(t, edDSA).public).pem

	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	p384PEM := encodeKey(t, p384.Public()).pem

	for name, body := range map[string][]byte{
		"an RSA key":                        rsaPEM,
		"an Ed25519 key":                    edPEM,
		"a P-384 key":                       p384PEM,
		"two blocks":                        slices.Concat(ecPEM, ecPEM),
		"a certificate type":                []byte(strings.Replace(string(ecPEM), "PUBLIC KEY", "CERTIFICATE", 2)),
		"no PEM":                            []byte(`{"keys":[]}`),
		"empty":                             nil,
		"a key after junk":                  slices.Concat([]byte("junk\n"), ecPEM),
		"a key after a malformed block":     slices.Concat([]byte("-----BEGIN CERTIFICATE-----\nAAAA\n"), ecPEM),
		"a key with an indented first line": slices.Concat([]byte("  "), ecPEM),
	} {
		if _, err := headerauth.ParseALBKey(body); !errors.Is(err, session.ErrMethodUnavailable) {
			t.Fatalf("%s: ParseALBKey() = %v, want %v", name, err, session.ErrMethodUnavailable)
		}
	}

	for name, body := range map[string][]byte{
		"a P-256 key":                   ecPEM,
		"a P-256 key after empty lines": slices.Concat([]byte("\n\n"), ecPEM),
	} {
		if _, err := headerauth.ParseALBKey(body); err != nil {
			t.Fatalf("%s: ParseALBKey() = %v, want no error", name, err)
		}
	}
}

// Layer 2: a preset accepts ES256 only, also when its key set holds a key
// of another algorithm and the token verifies with that key.
func TestAPresetRefusesAnAlgorithmThatItsKeySetHolds(t *testing.T) {
	t.Parallel()

	ec, rs := newSigner(t, es256), newSigner(t, rs256)
	ecJWK, rsaJWK := jwkOf(t, ec.public, keyID, es256), jwkOf(t, rs.public, "rsa-1", rs256)

	set, err := json.Marshal(map[string]any{"keys": []any{ecJWK, rsaJWK}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	ks := newKeyServer(t, map[string][]byte{"/jwks": set})
	setup := jwtSetup{preset: headerauth.PresetGoogleIAP, alg: es256, claim: ""}
	cfg := jwtConfig(setup, ks, &atomic.Bool{})
	cfg.HTTPClient = ks.client(t, loopback())
	m := newMethod(t, cfg)

	raw := encodeToken(t, rs, map[string]any{"alg": "RS256", "kid": "rsa-1", "typ": "JWT"},
		jwtShapes(setup).claims(alice()), base64.RawURLEncoding)

	_, err = m.FromRequest(t.Context(), facts(map[string][]string{headerauth.GoogleIAPHeader: {raw}}))
	if !errors.Is(err, session.ErrMethodAnswer) {
		t.Fatalf("FromRequest() = %v, want %v", err, session.ErrMethodAnswer)
	}
}

// Layer 2: a header member that names or holds a key is refused, so the
// key of a token always comes from the key URL.
func TestAHeaderMemberThatCarriesAKeyIsErrMethodAnswer(t *testing.T) {
	t.Parallel()

	keys := newIssuerKeys(t, es256)

	for _, s := range []jwtSetup{
		{preset: headerauth.PresetCustom, alg: es256, claim: ""},
		{preset: headerauth.PresetAWSALB, alg: es256, claim: ""},
	} {
		f := jwtFixture(s, keys)(t)

		for _, member := range []string{"jku", "jwk", "x5u", "x5c", "crit"} {
			h := f.JWT.Header()
			h[member] = "https://evil.example.com/keys"
			raw := f.JWT.Sign(t, h, f.JWT.Claims(alice()))

			_, err := f.Method.FromRequest(t.Context(), facts(map[string][]string{f.UserHeader: {raw}}))
			if !errors.Is(err, session.ErrMethodAnswer) {
				t.Fatalf("%s %s: FromRequest() = %v, want %v", s.preset, member, err, session.ErrMethodAnswer)
			}
		}
	}
}

// Layer 3: a token of Google IAP or a custom issuer must hold iat; the AWS
// ALB sends none.
func TestTheIssuedAtClaimIsRequiredWhereTheIssuerSendsIt(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		setup jwtSetup
		want  error
	}{
		{setup: jwtSetup{preset: headerauth.PresetGoogleIAP, alg: es256, claim: ""}, want: session.ErrMethodAnswer},
		{setup: jwtSetup{preset: headerauth.PresetCustom, alg: edDSA, claim: ""}, want: session.ErrMethodAnswer},
		{setup: jwtSetup{preset: headerauth.PresetAWSALB, alg: es256, claim: ""}, want: nil},
	} {
		f := jwtFixture(tc.setup, newIssuerKeys(t, tc.setup.alg))(t)
		c := f.JWT.Claims(alice())
		delete(c, "iat")
		raw := f.JWT.Sign(t, f.JWT.Header(), c)

		_, err := f.Method.FromRequest(t.Context(), facts(map[string][]string{f.UserHeader: {raw}}))
		if !errors.Is(err, tc.want) {
			t.Fatalf("%s: FromRequest() = %v, want %v", tc.setup.preset, err, tc.want)
		}
	}
}

// Layer 3: the key cache reads the key URL once while its keys are fresh,
// and a token with an unknown key ID reads it again at most once in
// KeyRetryAfter.
func TestTheKeyCacheLimitsTheReadsOfTheKeyURL(t *testing.T) {
	t.Parallel()

	var now atomic.Int64

	now.Store(fixedNow().UnixNano())
	clock := func() time.Time { return time.Unix(0, now.Load()).UTC() }

	good := newSigner(t, es256)

	set, err := json.Marshal(map[string]any{"keys": []any{jwkOf(t, good.public, keyID, es256)}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	setup := jwtSetup{preset: headerauth.PresetCustom, alg: es256, claim: ""}
	ks := newKeyServer(t, map[string][]byte{"/jwks": set})
	cfg := jwtConfig(setup, ks, &atomic.Bool{})
	cfg.HTTPClient = ks.client(t, loopback())
	cfg.Now = clock
	m := newMethod(t, cfg)

	shape := jwtShapes(setup)
	send := func(kid string) error {
		h := shape.header()
		h["kid"] = kid
		raw := encodeToken(t, good, h, shape.claims(alice()), base64.RawURLEncoding)
		_, err := m.FromRequest(t.Context(), facts(map[string][]string{shape.user: {raw}}))

		return err
	}

	for range 3 {
		if err := send(keyID); err != nil {
			t.Fatalf("FromRequest() = %v", err)
		}
	}

	for range 3 {
		if err := send("unknown"); !errors.Is(err, session.ErrMethodAnswer) {
			t.Fatalf("FromRequest() with an unknown key = %v, want %v", err, session.ErrMethodAnswer)
		}
	}

	// The read of the first request is less than KeyRetryAfter old, so an
	// unknown key reads nothing.
	if got := len(ks.requests()); got != 1 {
		t.Fatalf("the key URL got %d requests, want 1", got)
	}

	now.Add(int64(headerauth.KeyRetryAfter))

	if err := send("unknown"); !errors.Is(err, session.ErrMethodAnswer) {
		t.Fatalf("FromRequest() = %v, want %v", err, session.ErrMethodAnswer)
	}

	if got := len(ks.requests()); got != 2 {
		t.Fatalf("the key URL got %d requests, want 2", got)
	}
}

// alice is a person of the hostile tests.
func alice() sessiontest.TestPerson {
	return sessiontest.TestPerson{
		AuthTime: time.Time{}, Subject: "alice", UserName: "alice", Name: "Alice", Email: "alice@example.com",
		Groups: nil, GroupsPresent: false, Disabled: false,
	}
}

// Layer 1, the boundary of the configuration: the only mode is jwt. New
// refuses the mode plain, in which a header with no signature names a person.
func TestNewRefusesThePlainMode(t *testing.T) {
	t.Parallel()

	cfg := offlineConfig()
	cfg.Mode = "plain"

	if _, err := headerauth.New(cfg); !errors.Is(err, headerauth.ErrConfig) {
		t.Fatalf("New() with the mode plain = %v, want %v", err, headerauth.ErrConfig)
	}
}

// signedFacts returns a method whose proxy list is list, and the facts of a
// request that carries a valid token of the issuer of the method.
func signedFacts(t *testing.T, list ...netip.Prefix) (*headerauth.Method, session.RequestFacts) {
	t.Helper()

	good := newSigner(t, es256)

	set, err := json.Marshal(map[string]any{"keys": []any{jwkOf(t, good.public, keyID, es256)}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	setup := jwtSetup{preset: headerauth.PresetCustom, alg: es256, claim: ""}
	ks := newKeyServer(t, map[string][]byte{"/jwks": set})
	cfg := jwtConfig(setup, ks, &atomic.Bool{})
	cfg.HTTPClient, cfg.TrustedProxies = ks.client(t, loopback()), list

	shape := jwtShapes(setup)
	raw := encodeToken(t, good, shape.header(), shape.claims(alice()), base64.RawURLEncoding)

	return newMethod(t, cfg), facts(map[string][]string{shape.user: {raw}})
}

// Layer 1, the peer: a range matches each address inside it, and no address
// outside it.
func TestAPeerInsideAnIPv6RangeIsTrusted(t *testing.T) {
	t.Parallel()

	m, f := signedFacts(t, netip.MustParsePrefix("2001:db8::/32"))

	for peer, want := range map[string]error{
		"2001:db8::1":           nil,
		"2001:db8:ffff:1::9":    nil,
		"2001:db9::1":           session.ErrUntrustedSource,
		"2001:db7:ffff:ffff::1": session.ErrUntrustedSource,
		"::1":                   session.ErrUntrustedSource,
		"10.0.0.5":              session.ErrUntrustedSource,
	} {
		f.Peer = netip.MustParseAddr(peer)

		if _, err := m.FromRequest(t.Context(), f); !errors.Is(err, want) {
			t.Errorf("FromRequest() of the peer %s = %v, want %v", peer, err, want)
		}
	}
}

// Layer 1, the peer: a valid token from a peer outside the list is refused,
// also when X-Forwarded-For names a listed address.
func TestAForwardedForHeaderDoesNotMakeAPeerTrusted(t *testing.T) {
	t.Parallel()

	m, valid := signedFacts(t, proxies()...)

	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
	r.RemoteAddr = "192.0.2.7:4000"
	r.Header = http.Header{"X-Forwarded-For": {proxyPeer().String()}, "Forwarded": {"for=" + proxyPeer().String()}}

	maps.Copy(r.Header, valid.Headers)

	f := requestFacts(r, m)
	f.Client = proxyPeer()

	if _, err := m.FromRequest(t.Context(), f); !errors.Is(err, session.ErrUntrustedSource) {
		t.Fatalf("FromRequest() = %v, want %v", err, session.ErrUntrustedSource)
	}

	f.Peer = proxyPeer()

	if _, err := m.FromRequest(t.Context(), f); err != nil {
		t.Fatalf("FromRequest() of the listed peer = %v, want no error", err)
	}
}
