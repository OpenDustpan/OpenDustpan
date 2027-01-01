package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"time"

	serverapi "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/internal/consolesignin"
	"opendustpan.org/opendustpan/internal/dirrebind"
	"opendustpan.org/opendustpan/internal/oauth"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// OIDCProvider configures one OpenID Connect provider of the console
// sign-in. ID names the provider in the sign-in routes and in the subject
// of each principal that signs in through it, "<ID>:<sub>", so it must
// never change after the first sign-in. Issuer is the issuer URL of the
// provider, with HTTPS. ClientID and ClientSecret are the client of the
// server at the provider; the provider must know the redirect URI
// <public URL>/api/server/sign-in/<ID>/callback. Scopes are asked in
// addition to "openid". AutoCreate makes a principal at the first sign-in
// of a person, with no grant and no group; with false, an administrator
// makes each principal first. HTTPClient makes the requests to the
// provider: nil uses a client with a timeout of 10 seconds and the TLS
// version policy of WithTLSPolicy. A client with its own transport uses
// that transport, and the policy does not apply to it.
type OIDCProvider struct {
	HTTPClient   *http.Client
	ID           string
	DisplayName  string
	Issuer       string
	ClientID     string
	ClientSecret string
	Scopes       []string
	AutoCreate   bool
}

// WithOIDCProvider adds an OpenID Connect provider to the console sign-in.
// The sign-in needs the public URL (WithPublicURL) with HTTPS, and a store
// that keeps principals and sessions: both SQL adapters do.
func WithOIDCProvider(p OIDCProvider) Option {
	return func(o *settings) { o.oidcProviders = append(o.oidcProviders, p) }
}

// providerIDPattern is the form of a provider ID: a lower-case letter,
// then up to 31 lower-case letters, digits and hyphens.
var providerIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// errSignInSetup reports a sign-in configuration that the server cannot use.
var errSignInSetup = errors.New("console sign-in")

// noDevAdmin is the administrator of a server with no dev sign-in.
//
//nolint:gochecknoglobals // A frozen zero value.
var noDevAdmin = identity.Principal{
	TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Subject: "", DisplayName: "",
	Admin: false, TokenID: "", TokenExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
}

// signInCondition returns the condition that decides whether cfg has a
// console sign-in. A provider of the configuration or the dev sign-in turns it
// on. Otherwise the store must keep the sign-in providers and the sessions,
// and cfg must have a usable public URL. The first condition that fails is
// the cause, in the order that the person must fix them.
func signInCondition(cfg *settings, policies *session.Policies) consolesignin.Condition {
	switch {
	case len(cfg.oidcProviders) > 0 || len(cfg.ldapProviders) > 0:
		return consolesignin.Provider
	case cfg.devSignIn != nil:
		return consolesignin.Dev
	}

	if _, ok := cfg.namespaceStore.(providerStores); !ok {
		return consolesignin.NoProviders
	}

	if _, ok := cfg.namespaceStore.(session.Store); !ok || policies == nil {
		return consolesignin.NoSessions
	}

	if cfg.publicURL == "" {
		return consolesignin.NoPublicURL
	}

	resolver, err := baseurl.Parse(cfg.publicURL)
	if err != nil {
		return consolesignin.PublicURLNotUsable
	}

	if _, err = signInOrigin(resolver.String()); err != nil {
		return consolesignin.PublicURLNotUsable
	}

	return consolesignin.Stored
}

// newSignIn returns the console sign-in of cfg, or nil when cfg has none.
// The sign-in runs when cfg names a provider, or when the store keeps the
// providers of the API and cfg has an HTTPS public URL. With a store that
// keeps them, the API manages the providers in addition to those of cfg.
// gates are the failure gates that gatedAuthenticator built for tokens.
func newSignIn(
	cfg *settings, policies *session.Policies, tokens *accesstoken.Service, gates signInGates,
) (*serverapi.SignIn, error) {
	stores, stored := cfg.namespaceStore.(providerStores)
	if !signInCondition(cfg, policies).On() {
		return nil, nil //nolint:nilnil // No provider is a valid setup: the sign-in routes stay unmounted.
	}

	resolver, err := baseurl.Parse(cfg.publicURL)
	if err != nil {
		return nil, fmt.Errorf("%w: public URL: %w", errSignInSetup, err)
	}

	base := resolver.String()

	origin, err := signInOrigin(base)
	if err != nil {
		return nil, err
	}

	sessions, err := newSignInSessions(cfg, policies, tokens)
	if err != nil {
		return nil, err
	}

	providers, err := staticSignInProviders(cfg, base)
	if err != nil {
		return nil, err
	}

	in := newSignInServer(cfg, sessions, providers, origin)
	if cfg.devSignIn != nil {
		in.DevCode, in.DevAdmin = cfg.devSignIn.Code, cfg.devSignIn.Admin
	}

	if err := setSignInLimiters(gates, tokens, in); err != nil {
		return nil, err
	}

	if stored {
		if err := setStoredProviders(cfg, stores, base, in); err != nil {
			return nil, err
		}
	}

	return in, nil
}

// newSignInServer returns the sign-in configuration without the stored
// provider management that setStoredProviders adds later.
func newSignInServer(
	cfg *settings, sessions *session.Sessions, providers []serverapi.SignInProvider, origin string,
) *serverapi.SignIn {
	return &serverapi.SignIn{
		Directories:              nil,
		Rebind:                   nil,
		Service:                  nil,
		Sessions:                 sessions,
		Limiter:                  nil,
		Stored:                   nil,
		CASAllowedRanges:         rangeTexts(cfg.casAllowed),
		HeaderAllowedRanges:      rangeTexts(cfg.headerAllowed),
		Admin:                    nil,
		Providers:                providers,
		PasswordProviders:        nil,
		Origins:                  append([]string{origin}, cfg.allowedOrigins...),
		PasswordLimiter:          nil,
		Passkeys:                 nil,
		PasskeySignIn:            nil,
		PasskeyBeginLimiter:      nil,
		SecondFactorBeginLimiter: nil,
		PasskeyLimiter:           nil,
		SecondFactor:             nil,
		MFA:                      nil,
		DevCode:                  nil,
		DevAdmin:                 noDevAdmin,
		OnDevRefused:             devRefusalAudit(cfg),
		Sealer:                   nil, StateSealer: nil, OnExchangeLimit: exchangeLimitHook(cfg),
		ChallengeSealer: nil,
		Switch:          cfg.providerBinds, EnrollmentCodes: nil, TOTPEnrollment: nil,
	}
}

// setStoredProviders gives in the management of the providers of the API,
// with the rebind of a directory.
func setStoredProviders(cfg *settings, stores providerStores, base string, in *serverapi.SignIn) error {
	dirs, err := newDirectories(cfg)
	if err != nil {
		return err
	}

	admin, err := newProviderAdmin(cfg, stores, base, dirs.check)
	if err != nil {
		return err
	}

	dirs.admin = admin

	rebind, err := dirrebind.NewService(stores, cfg.now)
	if err != nil {
		return fmt.Errorf("sign-in provider rebind service: %w", err)
	}

	in.Directories = dirs
	in.Admin, in.Rebind = admin, rebind
	in.Stored = storedProvidersOf(cfg, admin, base)

	return nil
}

// newSignInSessions returns the session service of the console sign-in
// of cfg. A session applies the account inactivity rule of tokens, when
// tokens is not nil.
func newSignInSessions(
	cfg *settings, policies *session.Policies, tokens *accesstoken.Service,
) (*session.Sessions, error) {
	store, ok := cfg.namespaceStore.(session.Store)
	if !ok || policies == nil {
		return nil, fmt.Errorf("%w: the store keeps no sessions", errSignInSetup)
	}

	var inactivity session.InactivityRule
	if tokens != nil {
		inactivity = tokenInactivity{}
	}

	// A store with no sessions of the stored providers refuses each of them.
	providers, ok := cfg.namespaceStore.(session.ProviderSessionStore)
	if !ok {
		providers = nil
	}

	sessions, err := session.NewSessions(session.SessionsConfig{
		Store: store, Providers: providers, Inactivity: inactivity, Now: cfg.now,
	})
	if err != nil {
		return nil, fmt.Errorf("session service: %w", err)
	}

	return sessions, nil
}

// staticSignInProviders returns the providers of cfg for the public URL
// base.
func staticSignInProviders(cfg *settings, base string) ([]serverapi.SignInProvider, error) {
	providers := make([]serverapi.SignInProvider, 0, len(cfg.oidcProviders))

	for _, p := range cfg.oidcProviders {
		provider, err := signInProvider(p, base, providerDeps{
			now: cfg.now, tls: cfg.tlsPolicy, enabled: cfg.providerBinds.enabled(p.ID),
		}, providers)
		if err != nil {
			return nil, err
		}

		providers = append(providers, provider)
	}

	return providers, nil
}

// exchangeLimitHook counts each sign-in callback that meets the limit of the token
// requests. A server with no metrics counts nothing.
func exchangeLimitHook(cfg *settings) func(serverapi.ExchangeLimit) {
	return func(l serverapi.ExchangeLimit) {
		if cfg.observed != nil {
			cfg.observed.IncSignInExchangeLimit(string(l))
		}
	}
}

// newConsoleSignIn builds the session policy service and the console
// sign-in of cfg, and sets the session cookie check of cfg for the APIs
// other than the installation API. A session applies the account
// inactivity rule of tokens, when tokens is not nil. gates are the failure
// gates of the sign-in routes and of the password routes. Each result is nil
// when cfg has none.
func newConsoleSignIn(
	cfg *settings, tokens *accesstoken.Service, gates signInGates, ring *sessionkeysvc.Ring,
) (*session.Policies, *serverapi.SignIn, error) {
	policies, err := newSessionPolicyService(cfg)
	if err != nil {
		return nil, nil, err
	}

	signIn, err := newSignIn(cfg, policies, tokens, gates)
	if err != nil {
		return nil, nil, err
	}

	if signIn != nil {
		// The sign-in seals the access cookie and the request cookie with the ring. A store with no
		// session key ring cannot carry a console sign-in.
		if ring == nil {
			return nil, nil, fmt.Errorf("%w: the console sign-in needs the session key ring of the store",
				errSignInSetup)
		}

		signIn.Sealer, signIn.StateSealer = ring.Sealer(), ring.StateSealer()
		signIn.ChallengeSealer = ring.StateSealer()
	}

	if cfg.sessionCookies, err = sessionCookies(signIn, cfg); err != nil {
		return nil, nil, err
	}

	// The API, the local-user policy and the audit log name this condition,
	// so a person can see why the server has a console sign-in or not.
	cfg.consoleSignIn = signInCondition(cfg, policies)

	return policies, signIn, nil
}

// sessionCookies returns the session cookie check of the APIs other than
// the installation API, with the sessions and the origins of in. A nil in
// gives a nil check: those APIs then take access tokens only.
func sessionCookies(in *serverapi.SignIn, cfg *settings) (*sessionauth.Checker, error) {
	if in == nil {
		return nil, nil //nolint:nilnil // No sign-in is a valid setup: the APIs take access tokens only.
	}

	opts := []sessionauth.Option{sessionauth.WithSealer(in.Sealer), sessionauth.WithStepMethods(in.StepMethod)}
	if cfg.installationKind != installation.KindDev {
		opts = append(opts, sessionauth.RefuseDevSubjects(), sessionauth.OnDevRefused(devRefusalAudit(cfg)))
	}

	c, err := sessionauth.New(in.Sessions, in.Origins, opts...)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errSignInSetup, err)
	}

	return c, nil
}

// providerBinding is the store and the providers of the console sign-in,
// whose issuers the start binds. The zero value binds nothing.
type providerBinding struct {
	store session.ProviderStore
	// binds is the switch of the providers.
	binds     *providerBinds
	providers []session.Provider
}

// bindingOf returns the provider binding of cfg when signIn is not nil and
// the store keeps the providers, else the zero value. newSignIn already
// refused a store that keeps no sessions; both SQL adapters keep both.
func bindingOf(cfg *settings, signIn *serverapi.SignIn) providerBinding {
	if signIn == nil {
		return providerBinding{store: nil, binds: nil, providers: nil}
	}

	return staticBinding(cfg)
}

// staticBinding returns the provider binding of the configuration cfg, or the
// zero value when the store does not keep the providers.
func staticBinding(cfg *settings) providerBinding {
	store, ok := cfg.namespaceStore.(session.ProviderStore)
	if !ok {
		return providerBinding{store: nil, binds: nil, providers: nil}
	}

	providers := make([]session.Provider, 0, len(cfg.oidcProviders))
	for _, p := range cfg.oidcProviders {
		providers = append(providers, session.Provider{
			ID:                  p.ID,
			Issuer:              p.Issuer,
			UserinfoURL:         "",
			DirectoryURL:        "",
			DirectorySubject:    "",
			CASServerURL:        "",
			CASSubjectAttribute: "",
			HeaderIssuer:        "",
			HeaderKeySource:     "",
		})
	}

	for i := range cfg.ldapProviders {
		p := &cfg.ldapProviders[i]

		// The setup of the method refused an attribute that is not valid. With
		// an error the attribute is empty, and BindProviders refuses the start.
		subject, err := ldapSubject(p)
		if err != nil {
			subject = ""
		}

		providers = append(providers, session.Provider{
			ID:                  p.ID,
			Issuer:              "",
			UserinfoURL:         "",
			DirectoryURL:        p.URL,
			DirectorySubject:    string(subject),
			CASServerURL:        "",
			CASSubjectAttribute: "",
			HeaderIssuer:        "",
			HeaderKeySource:     "",
		})
	}

	return providerBinding{store: store, binds: cfg.providerBinds, providers: providers}
}

// signInBindings implements signinsvc.Bindings over the providers of the
// configuration and the stored providers.
type signInBindings struct {
	now func() time.Time
	// stored compares the providers that the API keeps. Nil refuses each one.
	stored  session.ProviderSessionStore
	binding providerBinding
}

// Bind implements signinsvc.Bindings. It does for one provider what the start
// does for each. A provider that is not in the configuration, and a store that
// keeps no providers, get session.ErrProviderNotFound.
func (b signInBindings) Bind(ctx context.Context, id string) error {
	for i := range b.binding.providers {
		if b.binding.providers[i].ID == id {
			return session.BindProviders(
				ctx,
				b.binding.store,
				[]session.Provider{b.binding.providers[i]},
				b.now().UTC(),
			)
		}
	}

	return fmt.Errorf("%w: %q is not in the configuration", session.ErrProviderNotFound, id)
}

// CheckStored implements signinsvc.Bindings. A store that keeps no providers gets
// session.ErrProviderNotFound.
func (b signInBindings) CheckStored(ctx context.Context, used *session.ProviderConfig) error {
	if b.stored == nil {
		return fmt.Errorf("%w: the store keeps no sign-in providers", session.ErrProviderNotFound)
	}

	return b.stored.CheckStoredProvider(ctx, used)
}

// tokenInactivity applies the account inactivity rule of the access token
// policy to the owner of a console session, so that a session does not
// keep an account alive that the token lookup and the sweep would end. The
// policy comes from the session lookup.
type tokenInactivity struct{}

// AccountInactive implements session.InactivityRule.
func (tokenInactivity) AccountInactive(o session.Owner, p session.AccountPolicy, now time.Time) bool {
	policy := accesstoken.DefaultPolicy()
	policy.Inactivity, policy.DisableAccounts = p.Inactivity, p.DisableAccounts

	return policy.AccountInactiveAt(accesstoken.Owner{
		ActiveAt: o.ActiveAt, DisabledAt: o.DisabledAt, ID: o.ID, Subject: o.Subject, DisplayName: o.DisplayName,
		Kind: o.Kind, BreakGlass: o.BreakGlass, External: false,
	}, now)
}

// usedTicketPruneEvery is the period of the deletion of the expired
// records of used CAS tickets and passkey responses.
const usedTicketPruneEvery = session.RequestLifetime

// pruneUsedTickets deletes the expired sign-in responses once each
// signInPruneEvery, until ctx is done. A failed run logs no error
// text, which may hold driver detail, and the next run tries again.
func (s *Server) pruneUsedTickets(ctx context.Context) {
	if s.usedTickets == nil && s.enrollmentCodes == nil {
		return
	}

	every := s.signInPruneEvery
	if every <= 0 {
		every = usedTicketPruneEvery
	}

	ticker := time.NewTicker(every)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.pruneUsedTicketsOnce(ctx)
		}
	}
}

// pruneUsedTicketsOnce deletes expired records of used CAS tickets and passkey responses.
func (s *Server) pruneUsedTicketsOnce(ctx context.Context) {
	s.pruneEnrollmentCodesOnce(ctx)
	if s.usedTickets == nil {
		return
	}

	n, err := s.usedTickets.PruneTickets(ctx, s.now())

	switch {
	case err != nil && !errors.Is(ctx.Err(), context.Canceled):
		s.logger.WarnContext(ctx, "prune of the used sign-in responses failed")
	case n > 0:
		s.logger.InfoContext(ctx, "pruned the used sign-in responses", slog.Int64("tickets", n))
	default:
	}
}

// pruneEnrollmentCodesOnce deletes the enrollment codes that expired, and
// writes the entry of the end of each one.
func (s *Server) pruneEnrollmentCodesOnce(ctx context.Context) {
	if s.enrollmentCodes == nil {
		return
	}

	n, err := s.enrollmentCodes.Prune(ctx)

	switch {
	case err != nil && !errors.Is(ctx.Err(), context.Canceled):
		s.logger.WarnContext(ctx, "prune of the expired enrollment codes failed")
	case n > 0:
		s.logger.InfoContext(ctx, "pruned the expired enrollment codes", slog.Int64("codes", n))
	default:
	}
}

// storedProvidersOf returns the lookup of the stored providers of admin, with
// the settings of cfg and the public URL base.
func storedProvidersOf(cfg *settings, admin *session.ProviderAdmin, base string) *storedProviders {
	return newStoredProviders(&storedProvidersConfig{
		Admin: admin, Base: base, HTTPClient: cfg.signInHTTPClient, TLS: cfg.tlsPolicy, Now: cfg.now,
		Tickets: ticketStoreOf(cfg), RootCAs: cfg.signInRoots, Loopback: cfg.signInLoopback,
		CASAllowed: cfg.casAllowed, HeaderAllowed: cfg.headerAllowed,
	})
}

// usedTicketStore is a store that keeps used CAS tickets.
type usedTicketStore struct {
	session.TicketStore
}

// ticketStoreOf returns the store of cfg when it keeps used CAS tickets, else
// nil. A server with no such store makes no CAS method.
func ticketStoreOf(cfg *settings) *usedTicketStore {
	store, ok := cfg.namespaceStore.(session.TicketStore)
	if !ok {
		return nil
	}

	return &usedTicketStore{TicketStore: store}
}

// signInOrigin returns the origin of the public URL base, which the
// console sign-in needs with HTTPS (HTTP only on a loopback host, for
// development and tests).
func signInOrigin(base string) (string, error) {
	if base == "" {
		return "", fmt.Errorf(
			"%w: set --public-url (DUSTPAN_PUBLIC_URL) to the address that people open in a browser",
			errSignInSetup,
		)
	}

	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("%w: public URL: %w", errSignInSetup, err)
	}

	host := u.Hostname()
	ip := net.ParseIP(host)
	loopback := host == "localhost" || (ip != nil && ip.IsLoopback())

	if u.Scheme != "https" && (u.Scheme != "http" || !loopback) {
		return "", fmt.Errorf("%w: the public URL %q must use https", errSignInSetup, base)
	}

	return u.Scheme + "://" + u.Host, nil
}

// providerDeps is what each sign-in provider of the configuration uses. The
// method reads enabled at each sign-in. When the provider has no HTTP client,
// its requests use tls.
type providerDeps struct {
	now     func() time.Time
	enabled func(ctx context.Context) (bool, error)
	tls     tlspolicy.Policy
}

// signInProvider returns the provider of p for the public URL base. It
// refuses an ID of the wrong form or one that an earlier provider has.
func signInProvider(
	p OIDCProvider, base string, deps providerDeps, earlier []serverapi.SignInProvider,
) (serverapi.SignInProvider, error) {
	var none serverapi.SignInProvider

	if !providerIDPattern.MatchString(p.ID) {
		return none, fmt.Errorf("%w: provider ID %q is not 1 to 32 lower-case letters, digits and hyphens "+
			"that start with a letter", errSignInSetup, p.ID)
	}

	if session.ReservedProviderID(p.ID) {
		return none, fmt.Errorf("%w: provider ID %q is reserved: use another ID", errSignInSetup, p.ID)
	}

	if slices.ContainsFunc(earlier, func(e serverapi.SignInProvider) bool { return e.ID == p.ID }) {
		return none, fmt.Errorf("%w: provider ID %q is used two times", errSignInSetup, p.ID)
	}

	// Defense in depth: the flag parser, the sign-in client and
	// session.BindProviders check the issuer too. This check stays so that an
	// embedder cannot start with an issuer that has a query, a fragment or
	// user information. It does not rely on those checks.
	if issuerErr := session.CheckIssuer(p.Issuer); issuerErr != nil {
		return none, fmt.Errorf("%w: provider %q: %w", errSignInSetup, p.ID, issuerErr)
	}

	client, err := oauth.NewLazy(oauth.Config{
		HTTPClient: p.HTTPClient, TLS: deps.tls, Now: deps.now,
		Issuer: p.Issuer, ClientID: p.ClientID, ClientSecret: p.ClientSecret,
		RedirectURL: base + "/api/server/sign-in/" + p.ID + "/callback", Scopes: p.Scopes,
	})
	if err != nil {
		return none, fmt.Errorf("%w: provider %q: %w", errSignInSetup, p.ID, err)
	}

	method, err := redirectMethod(client, p.ID, session.MethodOIDC, deps.enabled, deps.now)
	if err != nil {
		return none, fmt.Errorf("%w: %w", errSignInSetup, err)
	}

	displayName := p.DisplayName
	if displayName == "" {
		displayName = p.ID
	}

	return serverapi.SignInProvider{
		Method: method, Header: nil, ID: p.ID, DisplayName: displayName, Issuer: p.Issuer, ClientID: p.ClientID,
		Scopes: slices.Clone(p.Scopes), AutoCreate: p.AutoCreate, Stored: nil,
	}, nil
}

// errSignInUngated reports a console sign-in with access tokens and with no
// failure gate.
var errSignInUngated = errors.New(
	"console sign-in: the store keeps access tokens, but a sign-in failure gate is missing",
)

// setSignInLimiters sets the budgets of the sign-in routes and of the
// password routes of in from gates. A gate that gatedAuthenticator did not
// make stays nil in in: a nil gate in a non-nil interface would pass the nil
// checks of the handler. A nil limit means no failure limit, so with tokens
// it refuses a missing gate, and the server does not start.
func setSignInLimiters(gates signInGates, tokens *accesstoken.Service, in *serverapi.SignIn) error {
	// Defense in depth: gatedAuthenticator makes all the gates when the
	// store keeps tokens, and the assembly passes them here. This check stays
	// so that a new order of the assembly or a new caller cannot start the
	// sign-in routes with no failure limit.
	if tokens != nil && (gates.signInGate == nil || gates.passwordGate == nil || gates.passkeyGate == nil ||
		gates.passkeyBeginGate == nil || gates.secondFactorBeginGate == nil) {
		return errSignInUngated
	}

	if gates.signInGate != nil {
		in.Limiter = gates.signInGate
	}

	if gates.passwordGate != nil {
		in.PasswordLimiter = gates.passwordGate
	}

	if gates.passkeyGate != nil {
		in.PasskeyLimiter = gates.passkeyGate
	}

	if gates.passkeyBeginGate != nil {
		in.PasskeyBeginLimiter = gates.passkeyBeginGate
	}

	if gates.secondFactorBeginGate != nil {
		in.SecondFactorBeginLimiter = gates.secondFactorBeginGate
	}

	return nil
}
