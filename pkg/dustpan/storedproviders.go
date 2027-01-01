package dustpan

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"time"

	serverapi "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/casauth"
	"opendustpan.org/opendustpan/internal/dirrebind"
	"opendustpan.org/opendustpan/internal/egress/egresshttp"
	"opendustpan.org/opendustpan/internal/headerauth"
	"opendustpan.org/opendustpan/internal/oauth"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// WithSignInHTTPClient sets the HTTP client of the requests to the sign-in
// providers that the API keeps. Nil, the default, uses a client with a
// timeout of 10 seconds and the TLS version policy of WithTLSPolicy. A
// client with its own transport uses that transport, and the policy does
// not apply to it. A provider of WithOIDCProvider has its own client.
func WithSignInHTTPClient(c *http.Client) Option {
	return func(o *settings) { o.signInHTTPClient = c }
}

// WithSignInLoopbackForTests lets the server store and reach a CAS server or
// the key URL of a trusted header on a loopback address, with a certificate of
// roots, for tests. The egress rules refuse loopback otherwise. No flag and no setting reaches it.
func WithSignInLoopbackForTests(roots *x509.CertPool) Option {
	return func(o *settings) { o.signInLoopback, o.signInRoots = true, roots }
}

// WithCASAllowedRanges sets the address ranges that a connection to a CAS server
// may reach in addition to public addresses, for example the range of a CAS server
// on a private network. A range opens private-network addresses only (RFC 1918 and
// unique local). The server never opens loopback, link-local, cloud metadata,
// unspecified or multicast addresses, also inside a range, and NewServer refuses a
// range that is too wide (see egress.ParseAllowedRanges). The ranges are for the
// CAS providers only, and the provider API shows them.
func WithCASAllowedRanges(ranges ...netip.Prefix) Option {
	return func(o *settings) { o.casAllowed = slices.Clone(ranges) }
}

// WithHeaderAllowedRanges sets the address ranges that a connection to the
// key URL of a trusted header may reach in addition to public addresses, for
// example the range of a key server on a private network. A range opens
// private-network addresses only (RFC 1918 and unique local). The server never
// opens loopback, link-local, cloud metadata, unspecified or multicast
// addresses, also inside a range, and NewServer refuses a range that is too
// wide (see egress.ParseAllowedRanges). The ranges are for the trusted-header
// key URLs only, and the provider API shows them.
func WithHeaderAllowedRanges(ranges ...netip.Prefix) Option {
	return func(o *settings) { o.headerAllowed = slices.Clone(ranges) }
}

// providerStores is a store that keeps the sign-in providers of the API:
// their records, their issuer bindings and the data keys of their client
// secrets. Both SQL adapters are one.
type providerStores interface {
	session.ProviderConfigStore
	session.ProviderStore
	dirrebind.Store
	secret.InstallationKeyStore
}

// newProviderAdmin returns the service of the sign-in providers of the API
// for the store s and the public URL base. The providers of cfg are static: the
// API never changes them.
func newProviderAdmin(
	cfg *settings,
	s providerStores,
	base string,
	check func(context.Context, session.ProviderConfig) error,
) (*session.ProviderAdmin, error) {
	// Defense in depth: the flag parser refuses a range that is too wide, and the
	// egress rules never open loopback or metadata addresses. This check stays so
	// that an embedder cannot pass a wide range.
	for _, r := range cfg.casAllowed {
		if err := egress.CheckAllowedRange(r); err != nil {
			return nil, fmt.Errorf("%w: CAS allowed ranges: %w", errSignInSetup, err)
		}
	}

	// Defense in depth: the flag parser refuses a range that is too wide, and the
	// egress rules never open loopback or metadata addresses. This check stays so
	// that an embedder cannot pass a wide range.
	for _, r := range cfg.headerAllowed {
		if err := egress.CheckAllowedRange(r); err != nil {
			return nil, fmt.Errorf("%w: header key allowed ranges: %w", errSignInSetup, err)
		}
	}

	secrets, err := secret.NewInstallationSecrets(secret.InstallationConfig{
		Keys: s, Wrapper: cfg.secretWrapper, Now: cfg.now,
	})
	if err != nil {
		return nil, fmt.Errorf("installation secrets: %w", err)
	}

	static := make([]string, 0, len(cfg.oidcProviders)+len(cfg.ldapProviders))
	for _, p := range cfg.oidcProviders {
		static = append(static, p.ID)
	}

	static = append(static, ldapIDs(cfg)...)

	admin, err := session.NewProviderAdmin(session.ProviderAdminConfig{
		Directory: check,
		Store:     s, Secrets: secrets, Now: cfg.now, Static: static, Guard: signInPathOf(cfg),
		Logger: cfg.logger, Egress: signInEgress(cfg.signInLoopback), PublicURL: base, CASAllowed: cfg.casAllowed,
		HeaderAllowed: cfg.headerAllowed,
	})
	if err != nil {
		return nil, fmt.Errorf("sign-in provider service: %w", err)
	}

	return admin, nil
}

// signInEgress returns the address rules of the server URL of a stored provider
// and of the requests to it: public addresses only, and the loopback for tests.
// It holds no allowed range of the CAS servers.
func signInEgress(loopback bool) egress.Rules {
	return egress.Rules{Allow: nil, LoopbackForTests: loopback}
}

// storedProviders finds the enabled sign-in providers of the API for the
// sign-in routes. It reads the provider at each sign-in, so a change
// applies at once, and keeps the client of each provider while its stored
// record stays the same, so the client keeps its discovery document. A
// provider that is gone or disabled loses its client, and a provider that
// a delete and a create gave the same ID and version gets a new one.
type storedProviders struct {
	admin   *session.ProviderAdmin
	http    *http.Client
	tls     tlspolicy.Policy
	now     func() time.Time
	tickets *usedTicketStore
	roots   *x509.CertPool
	cache   map[string]cachedProvider
	base    string
	// casRules are the egress rules of the requests to a CAS server.
	casRules egress.Rules
	// headerRules are the egress rules of the read of the keys of a trusted
	// header. They never hold the allowed ranges of the CAS servers.
	headerRules egress.Rules
	mu          sync.Mutex
}

// storedProvidersConfig holds the dependencies of storedProviders. Base is the
// public URL. Tickets keeps the used CAS tickets, or is
// nil: the server then makes no CAS method. RootCAs and Loopback are
// for tests (see WithSignInLoopbackForTests): nil means the system roots.
type storedProvidersConfig struct {
	Admin      *session.ProviderAdmin
	HTTPClient *http.Client
	TLS        tlspolicy.Policy
	Now        func() time.Time
	Tickets    *usedTicketStore
	RootCAs    *x509.CertPool
	// CASAllowed are the private-network ranges of a CAS server.
	CASAllowed []netip.Prefix
	// HeaderAllowed are the private-network ranges of the key URL of a
	// trusted header.
	HeaderAllowed []netip.Prefix
	Base          string
	Loopback      bool
}

// cachedProvider is the client of one stored record of a provider.
type cachedProvider struct {
	provider serverapi.SignInProvider
	record   session.ProviderConfig
}

func newStoredProviders(cfg *storedProvidersConfig) *storedProviders {
	casRules := signInEgress(cfg.Loopback)
	casRules.Allow = slices.Clone(cfg.CASAllowed)

	headerRules := signInEgress(cfg.Loopback)
	headerRules.Allow = slices.Clone(cfg.HeaderAllowed)

	return &storedProviders{
		admin: cfg.Admin, http: cfg.HTTPClient, tls: cfg.TLS, now: cfg.Now, tickets: cfg.Tickets,
		roots: cfg.RootCAs, cache: map[string]cachedProvider{}, base: cfg.Base,
		casRules: casRules, headerRules: headerRules, mu: sync.Mutex{},
	}
}

// Provider implements serverapi.StoredProviders.
func (s *storedProviders) Provider(ctx context.Context, id string) (serverapi.SignInProvider, bool, error) {
	var none serverapi.SignInProvider

	// Defense in depth: the API refuses to store a reserved ID,
	// and the configuration refuses them too. This check stays for a
	// database that holds such a row from before, so that the row never
	// signs a person in.
	if !session.ValidProviderID(id) || session.ReservedProviderID(id) ||
		s.admin.Static(id) {
		return none, false, nil
	}

	p, err := s.admin.Get(ctx, id)
	if errors.Is(err, session.ErrProviderNotFound) {
		s.forget(id)

		return none, false, nil
	}

	if err != nil {
		return none, false, fmt.Errorf("read sign-in provider: %w", err)
	}

	// A directory has no redirect: its own route signs a person in.
	if !p.Enabled || p.Mode == session.ModeLDAP {
		s.forget(id)

		return none, false, nil
	}

	// The server cannot tell what the administrator set in a damaged provider, so
	// the provider signs nobody in.
	if err = p.Validate(); err != nil {
		s.forget(id)

		return none, false, fmt.Errorf("%w: %w", session.ErrMethodUnavailable, err)
	}

	s.mu.Lock()
	cached, ok := s.cache[id]
	s.mu.Unlock()

	if ok && sameRecord(&cached.record, &p) {
		return cached.provider, true, nil
	}

	// The build names its failure ErrMethodUnavailable, so the sign-in routes
	// answer that the provider is not available and record the refusal.
	provider, err := s.build(ctx, &p)
	if err != nil {
		return none, false, fmt.Errorf("%w: %w", session.ErrMethodUnavailable, err)
	}

	s.mu.Lock()
	replaced := s.cache[id]
	s.cache[id] = cachedProvider{provider: provider, record: p}
	s.mu.Unlock()

	closeIdle(replaced.provider)

	return provider, true, nil
}

// plainClient makes the plain OAuth 2.0 client of the stored provider p,
// which is in the oauth mode. The time of the authentication of its
// sessions is the time of the sign-in: the provider gives none (see
// oauth.PlainClient.Finish). The token freshness check reads only that
// time, so this is the one place where the freshness of such a session
// comes from.
func (s *storedProviders) plainClient(p *session.ProviderConfig, clientSecret string) (*oauth.PlainClient, error) {
	client, err := oauth.NewPlain(oauth.PlainConfig{
		HTTPClient: s.http, TLS: s.tls, Now: s.now,
		AuthorizationURL: p.OAuth.AuthorizationURL, TokenURL: p.OAuth.TokenURL,
		UserinfoURL: p.OAuth.UserinfoURL, ClientID: p.ClientID, ClientSecret: clientSecret,
		RedirectURL: s.redirect(p.ID), Scopes: p.Scopes, Claims: oauth.Claims{
			Name: p.OAuth.NameClaim, Username: p.OAuth.UsernameClaim,
			Email: p.OAuth.EmailClaim,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("plain OAuth client: %w", err)
	}

	return client, nil
}

// openIDClient makes the client of the stored provider p, which is in the
// oidc mode. It reads the discovery document at its first use.
func (s *storedProviders) openIDClient(p *session.ProviderConfig, clientSecret string) (*oauth.Lazy, error) {
	client, err := oauth.NewLazy(oauth.Config{
		HTTPClient: s.http, TLS: s.tls, Now: s.now, Issuer: p.Issuer, ClientID: p.ClientID, ClientSecret: clientSecret,
		RedirectURL: s.redirect(p.ID), Scopes: p.Scopes,
	})
	if err != nil {
		return nil, fmt.Errorf("OpenID client: %w", err)
	}

	return client, nil
}

// redirect returns the callback URL of the provider id.
func (s *storedProviders) redirect(id string) string {
	return s.base + "/api/server/sign-in/" + id + "/callback"
}

// forget drops the client of the provider id.
func (s *storedProviders) forget(id string) {
	s.mu.Lock()
	dropped := s.cache[id]
	delete(s.cache, id)
	s.mu.Unlock()

	closeIdle(dropped.provider)
}

// closeIdle closes the idle connections of p when its method keeps its own, so a
// change of a provider leaves none open. A sign-in that still uses the method
// goes on: only idle connections close.
func closeIdle(p serverapi.SignInProvider) {
	for _, m := range []any{p.Method, p.Header} {
		if c, ok := m.(interface{ Close() }); ok {
			c.Close()
		}
	}
}

// errNoTicketStore reports a CAS provider on a server whose store cannot refuse
// a used ticket.
var errNoTicketStore = errors.New("the store keeps no used CAS tickets")

// casMethod makes the sign-in method of the stored provider p, which is in the
// CAS mode. Its requests go through the egress rules, over HTTPS only. The
// service URL comes from the public URL, never from a request.
func (s *storedProviders) casMethod(p *session.ProviderConfig) (*casauth.Method, error) {
	if s.tickets == nil {
		return nil, errNoTicketStore
	}

	tickets, err := session.NewStoreTickets(s.tickets, s.now)
	if err != nil {
		return nil, fmt.Errorf("used CAS tickets: %w", err)
	}

	method, err := casauth.New(casauth.Config{
		TLS: s.tls, Enabled: enabledOf(s.admin, p.ID), Tickets: tickets, Now: s.now, RootCAs: s.roots, Resolver: nil,
		ServerURL: p.CASServerURL, ExternalURL: s.base, ProviderID: p.ID,
		SubjectAttribute: p.CASSubjectAttribute, UserNameAttribute: "", NameAttribute: "",
		EmailAttribute: "", GroupsAttribute: "", Rules: s.casRules, Timeout: 0,
	})
	if err != nil {
		return nil, fmt.Errorf("CAS method: %w", err)
	}

	return method, nil
}

// headerMethod makes the sign-in method of the stored provider p, which is in
// the header mode. The read of the keys of the issuer goes through the egress
// rules, over HTTPS only, and follows no redirect.
//
// Defense in depth: the store refuses a header provider that is not valid. This
// check stays so that a row from a restore or an edit of the database, for
// example with another key URL of a load balancer, signs nobody in.
func (s *storedProviders) headerMethod(p *session.ProviderConfig) (*headerauth.Method, error) {
	if err := p.Validate(); err != nil {
		return nil, fmt.Errorf("stored settings: %w", err)
	}

	method, err := headerauth.New(headerauth.Config{
		HTTPClient: egresshttp.ClientWith(s.headerRules, egress.NoRedirect, egress.HTTPSOnly, egresshttp.Options{
			TLS: s.tls, RootCAs: s.roots, Resolver: nil,
		}),
		Enabled: enabledOf(s.admin, p.ID), Now: s.now, ProviderID: p.ID, Mode: headerauth.ModeJWT,
		TrustedProxies: p.HeaderTrustedProxies, UserHeader: p.HeaderName,
		JWT: headerauth.JWTConfig{
			Preset: headerauth.Preset(p.HeaderPreset), Issuer: p.HeaderIssuer, Audience: p.HeaderAudience,
			KeyURL: p.HeaderKeyURL, Region: "", SignerARN: p.HeaderSignerARN, ClientID: p.HeaderClientID,
			GroupsClaim: "",
		},
		KeyTimeout: 0,
	})
	if err != nil {
		return nil, fmt.Errorf("trusted header method: %w", err)
	}

	return method, nil
}

// sameRecord reports whether a and b are the same stored record: each
// field, with the creation time, the sealed secret and the scopes.
func sameRecord(a, b *session.ProviderConfig) bool {
	return sameTimes(a, b) && sameSettings(a, b)
}

// sameTimes reports whether a and b have the same ID, version and times.
func sameTimes(a, b *session.ProviderConfig) bool {
	return a.ID == b.ID && a.Version == b.Version && a.CreatedAt.Equal(b.CreatedAt) && a.UpdatedAt.Equal(b.UpdatedAt)
}

// sameSettings reports whether a and b have the same settings.
func sameSettings(a, b *session.ProviderConfig) bool {
	return a.Mode == b.Mode && a.Issuer == b.Issuer && a.OAuth == b.OAuth && a.CASServerURL == b.CASServerURL &&
		a.CASSubjectAttribute == b.CASSubjectAttribute && bytes.Equal(a.Directory, b.Directory) &&
		sameHeader(a, b) && a.DisplayName == b.DisplayName && sameClient(a, b)
}

// sameClient reports whether a and b have the same client settings.
func sameClient(a, b *session.ProviderConfig) bool {
	return a.ClientID == b.ClientID && bytes.Equal(a.SealedSecret, b.SealedSecret) &&
		slices.Equal(a.Scopes, b.Scopes) && a.AutoCreate == b.AutoCreate && a.Enabled == b.Enabled
}

// sameHeader reports whether a and b have the same settings of a trusted header.
func sameHeader(a, b *session.ProviderConfig) bool {
	return a.HeaderPreset == b.HeaderPreset && a.HeaderName == b.HeaderName && a.HeaderIssuer == b.HeaderIssuer &&
		a.HeaderAudience == b.HeaderAudience && a.HeaderKeyURL == b.HeaderKeyURL &&
		a.HeaderSignerARN == b.HeaderSignerARN && a.HeaderClientID == b.HeaderClientID &&
		slices.Equal(a.HeaderTrustedProxies, b.HeaderTrustedProxies) && slices.Equal(a.Unreadable, b.Unreadable)
}

// build makes the method of the stored provider p.
func (s *storedProviders) build(ctx context.Context, p *session.ProviderConfig) (serverapi.SignInProvider, error) {
	var none serverapi.SignInProvider

	// Defense in depth: the validation of a stored provider refuses each
	// mode with no method. This check stays so that a row of another version
	// never signs a person in through the client of another mode. It comes
	// before the read of the client secret, so such a row opens no secret.
	var (
		method session.RedirectMethod
		header session.RequestMethod
		err    error
	)

	switch p.Mode {
	case session.ModeOIDC, session.ModeOAuth:
		method, err = s.clientMethod(ctx, p)
	case session.ModeCAS:
		method, err = s.casMethod(p)
	case session.ModeHeader:
		header, err = s.headerMethod(p)
	case session.ModeSAML, session.ModeLDAP:
		err = fmt.Errorf("%w: the mode %q has no sign-in method", session.ErrInvalidProvider, p.Mode)
	default:
		err = fmt.Errorf("%w: the mode %q is not known", session.ErrInvalidProvider, p.Mode)
	}

	if err != nil {
		return none, fmt.Errorf("sign-in provider %s: %w", p.ID, err)
	}

	return serverapi.SignInProvider{
		Method: method, Header: header, ID: p.ID, DisplayName: p.DisplayName, Issuer: "", ClientID: "", Scopes: nil,
		AutoCreate: p.AutoCreate, Stored: p.Used(),
	}, nil
}

// clientMethod makes the method of the stored provider p, which is in the
// oidc or the oauth mode, with its client secret.
func (s *storedProviders) clientMethod(
	ctx context.Context, p *session.ProviderConfig,
) (*oauth.Method, error) {
	clientSecret, err := s.admin.ClientSecret(ctx, *p)
	if err != nil {
		return nil, fmt.Errorf("client secret: %w", err)
	}

	var client oauth.MethodClient

	kind := session.MethodOIDC
	if p.Mode == session.ModeOAuth {
		client, err = s.plainClient(p, clientSecret)
		kind = session.MethodOAuth
	} else {
		client, err = s.openIDClient(p, clientSecret)
	}

	if err != nil {
		return nil, err
	}

	method, err := redirectMethod(client, p.ID, kind, enabledOf(s.admin, p.ID), s.now)
	if err != nil {
		return nil, err
	}

	return method, nil
}

// enabledOf returns the switch of the stored provider id: it reads the
// provider at each call, so a disable applies to a sign-in that started
// before it. A provider that is gone is off.
func enabledOf(admin *session.ProviderAdmin, id string) func(ctx context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		p, err := admin.Get(ctx, id)
		if errors.Is(err, session.ErrProviderNotFound) {
			return false, nil
		}

		if err != nil {
			return false, fmt.Errorf("read sign-in provider: %w", err)
		}

		return p.Enabled, nil
	}
}
