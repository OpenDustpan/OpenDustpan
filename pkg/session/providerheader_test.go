package session_test

import (
	"errors"
	"log/slog"
	"net/netip"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/session"
)

// testSignerARN is the ARN of a load balancer of the tests.
const testSignerARN = "arn:aws:elasticloadbalancing:eu-west-1:111122223333:loadbalancer/app/test/50dc6c495c0c9188"

// validHeaderProvider returns a valid provider in the header mode, with a
// custom issuer.
func validHeaderProvider() session.ProviderConfig {
	p := validProviderConfig()
	p.Mode, p.Issuer, p.ClientID, p.SealedSecret, p.Scopes = session.ModeHeader, "", "", nil, nil
	p.HeaderPreset, p.HeaderName = session.HeaderPresetCustom, "X-Auth-Token"
	p.HeaderIssuer, p.HeaderAudience = "https://proxy.example", "dustpan"
	p.HeaderKeyURL = "https://proxy.example/jwks.json"
	p.HeaderTrustedProxies = []netip.Prefix{
		netip.MustParsePrefix("10.0.0.5/32"), netip.MustParsePrefix("2001:db8::/32"),
	}

	return p
}

// googleProvider returns a valid provider of Google Cloud IAP.
func googleProvider() session.ProviderConfig {
	p := validHeaderProvider()
	p.HeaderPreset, p.HeaderName = session.HeaderPresetGoogleIAP, "X-Goog-Iap-Jwt-Assertion"
	p.HeaderIssuer, p.HeaderAudience = "https://cloud.google.com/iap", "/projects/1/global/backendServices/2"
	p.HeaderKeyURL = "https://www.gstatic.com/iap/verify/public_key-jwk"

	return p
}

// govSignerARN is a load balancer outside the standard partition of AWS. The
// administrator sets its key URL.
const govSignerARN = "arn:aws-us-gov:elasticloadbalancing:us-gov-west-1:111122223333:loadbalancer/app/test/" +
	"50dc6c495c0c9188"

// albProvider returns a valid provider of an AWS Application Load Balancer.
func albProvider() session.ProviderConfig {
	p := validHeaderProvider()
	p.HeaderPreset, p.HeaderName = session.HeaderPresetAWSALB, "X-Amzn-Oidc-Data"
	p.HeaderIssuer, p.HeaderAudience = "https://idp.example", ""
	p.HeaderSignerARN, p.HeaderClientID = testSignerARN, "app"
	p.HeaderKeyURL = "https://public-keys.auth.elb.eu-west-1.amazonaws.com/"

	return p
}

// headerCase is one change that makes a valid header provider not valid.
type headerCase struct {
	base   func() session.ProviderConfig
	change func(*session.ProviderConfig)
	name   string
}

// headerProxyCases are the proxy lists that a provider cannot have.
func headerProxyCases() []headerCase {
	out := make([]headerCase, 0, 8)

	for name, list := range map[string][]netip.Prefix{
		"no proxy":          nil,
		"host bits":         {netip.PrefixFrom(netip.MustParseAddr("10.0.0.5"), 24)},
		"each IPv4 address": {netip.MustParsePrefix("0.0.0.0/0")},
		"each IPv6 address": {netip.MustParsePrefix("::/0")},
		"zero prefix":       {{}},
		"IPv4-mapped IPv6":  {netip.MustParsePrefix("::ffff:10.0.0.5/128")},
		"one bad entry":     {netip.MustParsePrefix("10.0.0.5/32"), {}},
		"65 proxies":        make([]netip.Prefix, 65),
	} {
		if len(list) == 65 {
			for i := range list {
				list[i] = netip.MustParsePrefix("10.0.0.5/32")
			}
		}

		out = append(out, headerCase{
			name: "proxy list: " + name, base: validHeaderProvider,
			change: func(p *session.ProviderConfig) { p.HeaderTrustedProxies = list },
		})
	}

	return out
}

// TestHeaderNamesOfKnownProxies proves that a provider can have the name of the
// header that a common proxy sends, in any case.
func TestHeaderNamesOfKnownProxies(t *testing.T) {
	t.Parallel()

	for _, name := range []string{
		"Cf-Access-Jwt-Assertion", "cf-access-jwt-assertion", "X-Pomerium-Jwt-Assertion", "X-Forwarded-Access-Token",
		"x-auth-request-access-token", "X-" + strings.Repeat("a", 62),
	} {
		p := validHeaderProvider()
		p.HeaderName = name

		if err := p.Validate(); err != nil {
			t.Errorf("header name %s: %v, want no error", name, err)
		}
	}
}

// headerNameCases are the header names that a provider cannot have.
func headerNameCases() []headerCase {
	out := make([]headerCase, 0, 40)

	for _, name := range []string{
		"", "X Auth", "X-Auth:", "X-Auth\r\nX-Admin", "X_Auth", "1-Auth", strings.Repeat("a", 65), "Authorization",
		"authorization", "COOKIE", "Host", "X-Forwarded-For", "Forwarded", "X-Dustpan-Csrf", "Dustpan-Channel",
		"Content-Type", "Idempotency-Key", "X-Request-Id", "X-GitHub-Event", "X-Hub-Signature-256",
		"x-forwarded-for", "X-FORWARDED-FOR", "x-Dustpan-CSRF", "X-Du\u017ftpan-Csrf", "X-Reque\u017ft-Id", "Cf-Acce\u017f\u017f-Jwt-Assertion", "X-\u212aey", "X-Original-URL",
		"X-Rewrite-URL", "X-Client-IP", "X-B3-Traceid", "X-CSRF-Token", "Private-Token", "Api-Key", "Cf-Connecting-Ip", "X-", "X--Auth", "X-Auth\n", "X-" + strings.Repeat("a", 63),
	} {
		out = append(out, headerCase{
			name: "header name " + name, base: validHeaderProvider,
			change: func(p *session.ProviderConfig) { p.HeaderName = name },
		})
	}

	return out
}

// headerSettingCases are the other settings that a provider cannot have.
func headerSettingCases() []headerCase {
	userinfo := fakecred.URL("https", "u", "p", "proxy.example", "/jwks")
	custom, google, alb := validHeaderProvider, googleProvider, albProvider

	return []headerCase{
		{custom, func(p *session.ProviderConfig) { p.Mode = "plain" }, "the mode plain"},
		{validProviderConfig, func(p *session.ProviderConfig) { p.Mode = "plain" }, "plain without header settings"},
		{custom, func(p *session.ProviderConfig) { p.HeaderPreset = "plain" }, "the preset plain"},
		{custom, func(p *session.ProviderConfig) { p.HeaderPreset = "" }, "no preset"},
		{custom, func(p *session.ProviderConfig) { p.HeaderIssuer = "" }, "no issuer"},
		{custom, func(p *session.ProviderConfig) { p.HeaderIssuer = "a b" }, "issuer with a space"},
		{custom, func(p *session.ProviderConfig) { p.HeaderIssuer = "a\n" }, "issuer with a line feed"},
		{custom, func(p *session.ProviderConfig) { p.HeaderIssuer = userinfo }, "issuer with a password"},
		{custom, func(p *session.ProviderConfig) { p.HeaderAudience = "" }, "no audience"},
		{custom, func(p *session.ProviderConfig) { p.HeaderKeyURL = "" }, "no key URL"},
		{custom, func(p *session.ProviderConfig) { p.HeaderKeyURL = "http://proxy.example/jwks" }, "http key URL"},
		{custom, func(p *session.ProviderConfig) { p.HeaderKeyURL = "http://127.0.0.1/jwks" }, "http on loopback"},
		{custom, func(p *session.ProviderConfig) { p.HeaderKeyURL = userinfo }, "key URL with a password"},
		{custom, func(p *session.ProviderConfig) { p.HeaderKeyURL += "?x=1" }, "key URL with a query"},
		{custom, func(p *session.ProviderConfig) { p.HeaderSignerARN = testSignerARN }, "custom with a signer"},
		{custom, func(p *session.ProviderConfig) { p.HeaderClientID = "app" }, "custom with a header client ID"},
		{custom, func(p *session.ProviderConfig) { p.Issuer = "https://idp.example" }, "OIDC issuer"},
		{custom, func(p *session.ProviderConfig) { p.OAuth.TokenURL = "https://idp.example/t" }, "OAuth endpoint"},
		{custom, func(p *session.ProviderConfig) { p.CASServerURL = "https://cas.example" }, "CAS server URL"},
		{custom, func(p *session.ProviderConfig) { p.ClientID = "dustpan" }, "client ID"},
		{custom, func(p *session.ProviderConfig) { p.SealedSecret = []byte("sealed") }, "client secret"},
		{google, func(p *session.ProviderConfig) { p.HeaderIssuer = "https://evil.example" }, "Google with an issuer"},
		{
			google,
			func(p *session.ProviderConfig) { p.HeaderKeyURL = "https://evil.example/k" },
			"Google with a key URL",
		},
		{google, func(p *session.ProviderConfig) { p.HeaderName = "X-Auth" }, "Google with a header name"},
		{google, func(p *session.ProviderConfig) { p.HeaderAudience = "" }, "Google with no audience"},
		{alb, func(p *session.ProviderConfig) { p.HeaderSignerARN = "" }, "ALB with no signer"},
		{alb, func(p *session.ProviderConfig) {
			p.HeaderSignerARN = strings.Replace(testSignerARN, "eu-west-1", "evil.example/x", 1)
		}, "ALB with a region that is a path"},
		{alb, func(p *session.ProviderConfig) {
			p.HeaderSignerARN = strings.Replace(testSignerARN, "/app/", "/net/", 1)
		}, "ARN of a network load balancer"},
		{alb, func(p *session.ProviderConfig) { p.HeaderAudience = "dustpan" }, "ALB with an audience"},
		{alb, func(p *session.ProviderConfig) { p.HeaderIssuer = "" }, "ALB with no issuer"},
		{alb, func(p *session.ProviderConfig) { p.HeaderClientID = "a\nb" }, "ALB client ID with a line feed"},
		{
			alb,
			func(p *session.ProviderConfig) {
				p.HeaderSignerARN, p.HeaderKeyURL = govSignerARN, "https://keys.example/a"
			},
			"ALB key URL with no slash",
		},
		{
			alb,
			func(p *session.ProviderConfig) { p.HeaderKeyURL = "https://evil.example/" },
			"ALB in the standard partition with another key URL",
		},
		{alb, func(p *session.ProviderConfig) { p.HeaderName = "X-Auth" }, "ALB with a header name"},
		{
			validProviderConfig,
			func(p *session.ProviderConfig) { p.HeaderIssuer = "https://proxy.example" },
			"oidc with a header issuer",
		},
		{validCASProvider, func(p *session.ProviderConfig) {
			p.HeaderTrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.5/32")}
		}, "cas with a proxy list"},
	}
}

// TestValidateHeaderProviders proves that a header provider needs a signed
// token with an issuer, a key source and an audience or a signer, and a list of
// proxies that is not empty and not each address. The mode plain does not exist.
func TestValidateHeaderProviders(t *testing.T) {
	t.Parallel()

	for name, base := range map[string]func() session.ProviderConfig{
		"custom": validHeaderProvider, "google-iap": googleProvider, "aws-alb": albProvider,
		"an issuer that is a host name": func() session.ProviderConfig {
			p := validHeaderProvider()
			p.HeaderIssuer = "authenticate.example"

			return p
		},
	} {
		if err := base().Validate(); err != nil {
			t.Errorf("%s: Validate = %v, want nil", name, err)
		}
	}

	cases := append(headerSettingCases(), headerProxyCases()...)
	for _, tc := range append(cases, headerNameCases()...) {
		p := tc.base()
		tc.change(&p)

		err := p.Validate()
		if err == nil || !errors.Is(err, session.ErrInvalidProvider) {
			t.Errorf("%s: Validate = %v, want ErrInvalidProvider", tc.name, err)

			continue
		}

		if strings.Contains(err.Error(), "p@") || strings.Contains(err.Error(), "x=1") {
			t.Errorf("%s: error %q holds a part of a URL", tc.name, err)
		}
	}
}

// TestProviderAdminRefusesAKeyURLAddress proves that a create and a change refuse
// a key URL of a trusted header that the egress rules refuse, and store and bind
// nothing.
func TestProviderAdminRefusesAKeyURLAddress(t *testing.T) {
	t.Parallel()

	for _, refusedURL := range refusedServerURLs() {
		t.Run(refusedURL, func(t *testing.T) {
			t.Parallel()

			f := newAdminFixture(t)
			valid := validHeaderProvider()

			in := corpInput()
			in.ID, in.Mode, in.Issuer, in.ClientID, in.ClientSecret = "iap", session.ModeHeader, "", "", ""
			in.Scopes, in.HeaderPreset, in.HeaderName = nil, valid.HeaderPreset, valid.HeaderName
			in.HeaderIssuer, in.HeaderAudience = valid.HeaderIssuer, valid.HeaderAudience
			in.HeaderKeyURL, in.HeaderTrustedProxies = refusedURL, valid.HeaderTrustedProxies

			_, err := f.admin.Create(t.Context(), sessionCallerEntry(), in, allowReach)
			if !errors.Is(err, session.ErrInvalidProvider) || !errors.Is(err, egress.ErrRefused) {
				t.Fatalf("create = %v, want ErrInvalidProvider of the egress rules", err)
			}

			if len(f.store.providers) != 0 || len(f.binder.issuers) != 0 {
				t.Fatalf("the refused create left %v and %v", f.store.providers, f.binder.issuers)
			}

			in.HeaderKeyURL = valid.HeaderKeyURL

			p, err := f.admin.Create(t.Context(), sessionCallerEntry(), in, allowReach)
			if err != nil {
				t.Fatalf("create with a public name: %v", err)
			}

			var change session.ProviderChange

			change.Version, change.HeaderKeyURL = p.Version, &refusedURL

			_, _, err = f.admin.Update(t.Context(), sessionCallerEntry(), p.ID, change, allowReach)
			if !errors.Is(err, egress.ErrRefused) {
				t.Fatalf("change = %v, want a refusal of the egress rules", err)
			}
		})
	}
}

// headerAdminWithKeyRanges returns an admin fixture with the private ranges of
// the trusted-header key URL set to ranges and no CAS range.
func headerAdminWithKeyRanges(t *testing.T, ranges ...netip.Prefix) adminFixture {
	t.Helper()

	store := newMemProviderConfigs()
	admin, err := session.NewProviderAdmin(session.ProviderAdminConfig{
		Store: store, Secrets: xorSealer{}, Now: time.Now, Static: nil, Guard: nil,
		Logger: slog.New(slog.DiscardHandler), Egress: egress.Rules{Allow: nil, LoopbackForTests: false},
		PublicURL: "https://dustpan.example", CASAllowed: nil, HeaderAllowed: ranges, Directory: nil,
	})
	if err != nil {
		t.Fatalf("provider admin: %v", err)
	}

	return adminFixture{admin: admin, store: store, binder: store.binder}
}

// headerInputPrivate returns a new provider "iap" with the key URL keyURL.
func headerInputPrivate(keyURL string) session.ProviderInput {
	valid := validHeaderProvider()
	in := corpInput()
	in.ID, in.Mode, in.Issuer, in.ClientID, in.ClientSecret = "iap", session.ModeHeader, "", "", ""
	in.Scopes, in.HeaderPreset, in.HeaderName = nil, valid.HeaderPreset, valid.HeaderName
	in.HeaderIssuer, in.HeaderAudience = valid.HeaderIssuer, valid.HeaderAudience
	in.HeaderKeyURL, in.HeaderTrustedProxies = keyURL, valid.HeaderTrustedProxies

	return in
}

// TestProviderAdminHeaderAllowedRanges proves that a private key URL of a
// trusted header is refused with no range, with the setting that helps, and
// that a range of the server accepts only private-network addresses inside it.
func TestProviderAdminHeaderAllowedRanges(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	f := newAdminFixture(t)

	_, err := f.admin.Create(ctx, sessionCallerEntry(), headerInputPrivate("https://10.20.0.5/jwks.json"), allowReach)
	if !errors.Is(err, session.ErrInvalidProvider) || !errors.Is(err, egress.ErrRefused) ||
		!strings.Contains(err.Error(), "--header-allowed-ranges") {
		t.Fatalf("create with no range = %v, want a refusal that names --header-allowed-ranges", err)
	}

	if len(f.store.providers) != 0 || len(f.binder.issuers) != 0 {
		t.Fatalf("the refused create left %v and %v", f.store.providers, f.binder.issuers)
	}

	allowed := headerAdminWithKeyRanges(t, netip.MustParsePrefix("10.20.0.0/16"))

	_, createErr := allowed.admin.Create(
		ctx, sessionCallerEntry(), headerInputPrivate("https://10.20.0.5/jwks.json"), allowReach,
	)
	if createErr != nil {
		t.Fatalf("create with an allowed key URL = %v, want success", createErr)
	}

	for _, keyURL := range []string{
		"https://10.21.0.5/jwks.json",
		"https://127.0.0.1/jwks.json",
		"https://169.254.169.254/jwks.json",
		"https://[fd00:ec2::254]/jwks.json",
	} {
		refuser := headerAdminWithKeyRanges(t, netip.MustParsePrefix("10.20.0.0/16"))
		_, err := refuser.admin.Create(ctx, sessionCallerEntry(), headerInputPrivate(keyURL), allowReach)
		if !errors.Is(err, session.ErrInvalidProvider) || !errors.Is(err, egress.ErrRefused) {
			t.Errorf("create with the key URL %s = %v, want a refusal of the egress rules", keyURL, err)
		}
	}
}

// TestProviderAdminCASRangesDoNotOpenAKeyURL proves that the allowed ranges of
// the CAS servers do not let a trusted header read its keys from a private
// address.
func TestProviderAdminCASRangesDoNotOpenAKeyURL(t *testing.T) {
	t.Parallel()

	store := newMemProviderConfigs()
	admin, err := session.NewProviderAdmin(session.ProviderAdminConfig{
		Store: store, Secrets: xorSealer{}, Now: time.Now, Static: nil, Guard: nil,
		Logger: slog.New(slog.DiscardHandler), Egress: egress.Rules{Allow: nil, LoopbackForTests: false},
		PublicURL: "https://dustpan.example", CASAllowed: []netip.Prefix{netip.MustParsePrefix("10.20.0.0/16")},
		HeaderAllowed: nil, Directory: nil,
	})
	if err != nil {
		t.Fatalf("provider admin: %v", err)
	}

	_, err = admin.Create(
		t.Context(),
		sessionCallerEntry(),
		headerInputPrivate("https://10.20.0.5/jwks.json"),
		allowReach,
	)
	if !errors.Is(err, session.ErrInvalidProvider) || !errors.Is(err, egress.ErrRefused) {
		t.Fatalf("create with a CAS range only = %v, want a refusal of the egress rules", err)
	}
}

// govALBProvider is a load balancer in a partition whose key URL is free.
func govALBProvider() session.ProviderConfig {
	p := albProvider()
	p.HeaderSignerARN, p.HeaderKeyURL = govSignerARN, "https://keys.example/"

	return p
}

// TestBindProvidersHeader proves that a header provider ID stays with its
// issuer and the source of its keys. A change of the other settings is no other
// binding.
func TestBindProvidersHeader(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		base   func() session.ProviderConfig
		change func(*session.ProviderConfig)
		want   error
	}{
		"same": {validHeaderProvider, func(*session.ProviderConfig) {}, nil},
		"another proxy list": {validHeaderProvider, func(p *session.ProviderConfig) {
			p.HeaderTrustedProxies = p.HeaderTrustedProxies[:1]
		}, nil},
		"another issuer": {validHeaderProvider, func(p *session.ProviderConfig) {
			p.HeaderIssuer = "https://evil.example"
		}, session.ErrIssuerChanged},
		"another key URL": {validHeaderProvider, func(p *session.ProviderConfig) {
			p.HeaderKeyURL = "https://evil.example/jwks"
		}, session.ErrIssuerChanged},
		"another key URL of a load balancer": {albProvider, func(p *session.ProviderConfig) {
			p.HeaderKeyURL = "https://evil.example/"
		}, session.ErrIssuerChanged},
		"another preset with the same text": {govALBProvider, func(p *session.ProviderConfig) {
			issuer := p.HeaderIssuer + "#" + p.HeaderSignerARN
			keyURL := p.HeaderKeyURL
			*p = validHeaderProvider()
			p.HeaderIssuer, p.HeaderKeyURL = issuer, keyURL
		}, session.ErrInvalidProvider},
		"another load balancer": {albProvider, func(p *session.ProviderConfig) {
			p.HeaderSignerARN = strings.Replace(testSignerARN, "111122223333", "999922223333", 1)
		}, session.ErrIssuerChanged},
	} {
		store := &memoryProviders{err: nil, issuers: map[string]string{}}
		p := tc.base()

		if err := session.BindProviders(t.Context(), store, []session.Provider{p.Binding()}, checkNow()); err != nil {
			t.Fatalf("%s: first bind = %v", name, err)
		}

		tc.change(&p)

		err := session.BindProviders(t.Context(), store, []session.Provider{p.Binding()}, checkNow())
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: second bind = %v, want %v", name, err, tc.want)
		}
	}
}

// TestBindProvidersRefusesAHeaderProviderThatIsNotValid sends header settings
// that are not valid straight to the session layer, as if the check of the
// provider settings had let them through. Nothing is bound.
func TestBindProvidersRefusesAHeaderProviderThatIsNotValid(t *testing.T) {
	t.Parallel()

	userinfo := fakecred.URL("https", "u", "p", "proxy.example", "/jwks")

	for _, change := range []func(*session.Provider){
		func(p *session.Provider) { p.HeaderIssuer = "" },
		func(p *session.Provider) { p.HeaderIssuer = userinfo },
		func(p *session.Provider) { p.HeaderKeySource = "" },
		func(p *session.Provider) { p.HeaderKeySource = "http://proxy.example/jwks" },
		func(p *session.Provider) { p.HeaderKeySource = userinfo },
		func(p *session.Provider) { p.HeaderKeySource = "arn:aws:iam::111122223333:role/x" },
		func(p *session.Provider) { p.HeaderKeySource = testSignerARN },
		func(p *session.Provider) { p.HeaderKeySource = testSignerARN + "#http://proxy.example/" },
		func(p *session.Provider) {
			p.HeaderKeySource = "arn:aws:iam::111122223333:role/x#https://proxy.example/"
		},
	} {
		store := &memoryProviders{err: nil, issuers: map[string]string{}}
		p := validHeaderProvider().Binding()
		change(&p)

		err := session.BindProviders(t.Context(), store, []session.Provider{p}, checkNow())
		if err == nil || !errors.Is(err, session.ErrInvalidProvider) || strings.Contains(err.Error(), "p@") {
			t.Errorf("bind %+v = %v, want ErrInvalidProvider with no password", p, err)
		}

		if len(store.issuers) != 0 {
			t.Errorf("a refused bind stored %v", store.issuers)
		}
	}
}

// headerInput returns the request of a new header provider corp with the given
// preset and only the settings that no preset gives.
func headerInput(preset string) session.ProviderInput {
	in := corpInput()
	in.Mode, in.Issuer, in.ClientID, in.ClientSecret, in.Scopes = session.ModeHeader, "", "", "", nil
	in.HeaderPreset = preset
	in.HeaderTrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.5/32")}

	return in
}

// TestProviderAdminHeaderPresets proves that a new provider stores and records
// each value that its preset gives, and that the caller sets the others.
func TestProviderAdminHeaderPresets(t *testing.T) {
	t.Parallel()

	google, alb := headerInput(session.HeaderPresetGoogleIAP), headerInput(session.HeaderPresetAWSALB)
	google.HeaderAudience = "/projects/1/global/backendServices/2"
	alb.HeaderIssuer, alb.HeaderSignerARN = "https://idp.example", testSignerARN

	for name, tc := range map[string]struct {
		in   session.ProviderInput
		want map[string]string
	}{
		"google-iap": {google, map[string]string{
			"header.preset": "google-iap", "header.name": "X-Goog-Iap-Jwt-Assertion",
			"header.issuer":         "https://cloud.google.com/iap",
			"header.keyURL":         "https://www.gstatic.com/iap/verify/public_key-jwk",
			"header.audience":       "/projects/1/global/backendServices/2",
			"header.trustedProxies": "10.0.0.5/32",
		}},
		"aws-alb": {alb, map[string]string{
			"header.preset": "aws-alb", "header.name": "X-Amzn-Oidc-Data", "header.issuer": "https://idp.example",
			"header.keyURL":    "https://public-keys.auth.elb.eu-west-1.amazonaws.com/",
			"header.signerArn": testSignerARN, "header.trustedProxies": "10.0.0.5/32",
		}},
	} {
		f := newAdminFixture(t)

		p, err := f.admin.Create(t.Context(), sessionCallerEntry(), tc.in, allowReach)
		if err != nil {
			t.Fatalf("%s: create: %v", name, err)
		}

		if p.HeaderName != tc.want["header.name"] || p.HeaderKeyURL != tc.want["header.keyURL"] ||
			p.HeaderIssuer != tc.want["header.issuer"] || len(p.SealedSecret) != 0 {
			t.Errorf("%s: provider = %+v, want the values of the preset and no client secret", name, p)
		}

		changes := changeKeys(f.store.entries[0])
		for key, want := range tc.want {
			if changes[key].New != want {
				t.Errorf("%s: audit %s = %q, want %q", name, key, changes[key].New, want)
			}
		}
	}
}

// TestProviderAdminHeaderProxyChange proves that a change of the proxy list
// writes the alert of a sensitive setting and records the old and the new list,
// and that an empty list changes nothing.
func TestProviderAdminHeaderProxyChange(t *testing.T) {
	t.Parallel()

	f := newAlertFixture(t)
	in := headerInput("")
	in.HeaderName, in.HeaderIssuer, in.HeaderAudience = "X-Auth-Token", "https://proxy.example", "dustpan"
	in.HeaderKeyURL = "https://proxy.example/jwks.json"

	if _, err := f.admin.Create(t.Context(), sessionCallerEntry(), in, allowReach); err != nil {
		t.Fatalf("create: %v", err)
	}

	checkAlert(t, takeAlerts(t, f.buf), "create", "header.trustedProxies")

	var none []netip.Prefix

	var c session.ProviderChange

	c.Version, c.HeaderTrustedProxies = 1, &none

	_, _, err := f.admin.Update(t.Context(), sessionCallerEntry(), "corp", c, allowReach)
	if !errors.Is(err, session.ErrInvalidProvider) {
		t.Fatalf("change to an empty list = %v, want ErrInvalidProvider", err)
	}

	if got := takeAlerts(t, f.buf); len(got) != 0 {
		t.Fatalf("a refused change wrote %+v", got)
	}

	list := []netip.Prefix{netip.MustParsePrefix("10.0.0.6/32"), netip.MustParsePrefix("2001:db8::/32")}
	c.HeaderTrustedProxies = &list

	if _, _, err := f.admin.Update(t.Context(), sessionCallerEntry(), "corp", c, allowReach); err != nil {
		t.Fatalf("change: %v", err)
	}

	checkAlert(t, takeAlerts(t, f.buf), "change", "header.trustedProxies")

	got := changeKeys(f.store.entries[len(f.store.entries)-1])["header.trustedProxies"]
	if got.Old == nil || *got.Old != "10.0.0.5/32" || !strings.Contains(got.New, "10.0.0.6/32") ||
		!strings.Contains(got.New, "2001:db8::/32") {
		t.Fatalf("audit change = %+v, want the old and the new list", got)
	}
}
