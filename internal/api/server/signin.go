package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"sync/atomic"
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/devcode"
	"opendustpan.org/opendustpan/internal/dirrebind"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/signinchallenge"
	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/internal/signinsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/session"
)

// Names of the cookies and the header of the console sign-in. The prefix
// __Host- makes the browser refuse a cookie that is not Secure, that names
// a Domain, or whose Path is not "/".
const (
	// SessionCookie carries the secret of a console session.
	SessionCookie = sessionauth.Cookie
	// SignInCookie holds the sealed request of one sign-in, from its start to
	// its callback.
	SignInCookie = session.SignInRequestCookie
	// CSRFHeader carries the CSRF value of the session on each request with
	// the session cookie whose method is not GET, HEAD or OPTIONS. Header
	// names ignore case: the docs write it X-Dustpan-CSRF.
	CSRFHeader = sessionauth.CSRFHeader
)

// Paths of the sign-in routes.
const (
	signInPath = "/api/server/sign-in/{provider}"
	// signInStartPrefix starts the path of the start of a sign-in, before
	// the provider ID.
	signInStartPrefix = "/api/server/sign-in/"
	callbackPath      = "/api/server/sign-in/{provider}/callback"
	sessionPath       = "/api/server/session"
	signOutPath       = "/api/server/sign-out"
)

// defaultReturnPath is where the browser goes after a sign-in that names
// no return path.
const defaultReturnPath = "/"

// Errors of the sign-in routes.
var (
	errUnknownProvider = errors.New("unknown sign-in provider")
	errProviderDown    = errors.New("identity provider is not available: try again later")
	errReturnPath      = fmt.Errorf(
		"return path is not a path of this server of at most %d bytes", session.MaxReturnPathLength,
	)
	errSignInFailed           = errors.New("sign-in failed: start the sign-in again")
	errRemovalAlertUnrecorded = errors.New("the removal alert and its audit entry could not be written")
	errSignInRefused          = errcode.Refusal(errcode.SignInRefused, "sign-in refused")
	errNoSession              = errors.New("the request has no console session")
	errCSRF                   = sessionauth.ErrCSRF
	errOtherSite              = sessionauth.ErrOtherSite
	errFreshParam             = errors.New(`the query parameter fresh must be "1" or absent`)
	// errProviderOff is the answer of a sign-in through a provider of the
	// configuration that the server keeps off. The list of the sign-in
	// providers shows the reason in offReason.
	errProviderOff = &codedError{
		status: http.StatusServiceUnavailable, code: errcode.SignInUnavailable, args: nil,
		message: "the sign-in provider is off: try again later, or ask an administrator to read the reason in the " +
			"list of the sign-in providers",
	}
)

// SignInLimiter is the per-address limit of the sign-in routes. It has its
// own budget, apart from the token lookups. *authgate.Gate meets it.
type SignInLimiter interface {
	// Admit waits or refuses as a failed token lookup of the same address
	// does. It returns an error that wraps identity.ErrRateLimited.
	Admit(ctx context.Context) error
	// Fail counts one failure of the address of the request.
	Fail(ctx context.Context)
}

// CallbackLimiter is the limit of the starts and the callbacks of the sign-in.
type CallbackLimiter interface {
	SignInLimiter
	// Take admits the request as Admit does, and takes one unit of the budget
	// before the callback calls the identity provider.
	Take(ctx context.Context) (*authgate.Unit, error)
}

// SignInProvider is one provider of the console sign-in. Method is the sign-in
// method of a redirect provider: OpenID Connect, plain OAuth 2.0 or CAS, for
// example an *oauth.Method. Header is the sign-in method of a provider that
// reads the signed header of a proxy. A provider has exactly one of them. ID is part of the subject of each principal
// that signs in
// through it, so it must never change after the first sign-in. AutoCreate
// makes a principal at the first sign-in of a person; with false, an
// administrator makes each principal first.
type SignInProvider struct {
	Method      session.RedirectMethod
	Header      session.RequestMethod
	ID          string
	DisplayName string
	// Issuer, ClientID and Scopes are the effective settings of a provider
	// of the configuration of the server. The list of the sign-in providers
	// shows them. A stored provider reads them from its own record, so these
	// fields stay empty for it. They never hold the client secret.
	Issuer     string
	ClientID   string
	Scopes     []string
	AutoCreate bool
	// Stored is what the method uses of a provider that the API keeps, or nil for a
	// provider of the configuration. The sign-in compares it with the stored
	// provider before it reaches the person and when it creates the session.
	Stored *session.ProviderConfig
}

// SignIn configures the console sign-in. Sessions is required. A nil
// Limiter sets no failure limit. Origins are the origins that may send a
// request with the session cookie: the origin of the public URL first, and each
// allowed origin of the console.
//
// Providers are the providers of the configuration of the server. Stored
// finds the providers that the API keeps, and Admin manages them; with a
// nil Admin, no provider route is mounted. A provider of the
// configuration wins over a stored provider with the same ID.
type SignIn struct {
	Sessions *session.Sessions
	// Service is the sign-in service. It is required: the callback and the
	// password sign-in start a session only through it.
	Service *signinsvc.Service
	Limiter CallbackLimiter
	Stored  StoredProviders
	// Directories finds the LDAP providers that the API keeps. Nil means that
	// the API keeps none.
	Directories StoredDirectories
	Admin       *session.ProviderAdmin
	// Rebind binds an LDAP provider to another directory. It is required with
	// Admin.
	Rebind    *dirrebind.Service
	Providers []SignInProvider
	// CASAllowedRanges are the private-network ranges that a CAS server can be
	// in. The answer of a CAS provider shows them.
	CASAllowedRanges []string
	// HeaderAllowedRanges are the private-network ranges that the key URL of
	// a trusted header can be in. The answer of a header provider shows them.
	HeaderAllowedRanges []string
	// PasswordProviders are the providers of the configuration that check a
	// user name and a password at a directory. Their route needs
	// PasswordLimiter too.
	PasswordProviders []PasswordProvider
	Origins           []string
	// PasswordLimiter is the per-address budget of the routes that check a
	// password or a one-time code of a local user: the password sign-in, the
	// redeem of a code and the change of the own password. It is a budget of
	// its own, so these routes never spend the budget of the other sign-ins.
	// Nil mounts none of these routes.
	PasswordLimiter SignInLimiter
	// Passkeys is the service of the passkeys of the caller. A passkey needs
	// the console session of a person, so it belongs to the console sign-in.
	// Nil mounts no passkey route: the server keeps no passkeys, or its public
	// URL gives no relying party.
	Passkeys PasskeyService
	// PasskeySignIn is the part of the service of the passkeys that the
	// passkey sign-in uses. Nil mounts no passkey sign-in route.
	PasskeySignIn PasskeySignInService
	// PasskeyBeginLimiter is the per-address budget of the begins of a passkey
	// sign-in. It slows a begin over the budget and never refuses it. Nil mounts
	// no passkey sign-in route.
	PasskeyBeginLimiter PasskeyBudget
	// PasskeyLimiter is the per-address budget of the failed responses of a
	// passkey sign-in. Nil mounts no passkey sign-in route.
	PasskeyLimiter PasskeyBudget
	// SecondFactorBeginLimiter is the per-address budget of the starts of a
	// passkey as a second factor. Nil mounts no second factor route.
	SecondFactorBeginLimiter PasskeyBudget
	// SecondFactor turns a pending sign-in into a session. Nil mounts no
	// second-factor route: the server has no built-in MFA.
	SecondFactor SecondFactorService
	// EnrollmentCodes issues the codes that let a person with no factor enroll
	// the first one. Nil mounts no enrollment code route.
	EnrollmentCodes EnrollmentCodeService
	// TOTPEnrollment adds the TOTP factor of a person. Nil mounts no route of
	// the factor.
	TOTPEnrollment TOTPEnrollmentService
	// MFA reads the policy of built-in MFA for the fresh step. Nil means the
	// default policy.
	MFA mfa.PolicySource
	// DevCode is the one-time code of opendustpan dev. With it, the handler
	// mounts the route that signs a browser in as the dev administrator.
	// Nil mounts no such route.
	DevCode *devcode.Code
	// DevAdmin is the bootstrap administrator of opendustpan dev. The dev
	// sign-in grants the role of the site administrator as DevAdmin, and
	// refuses to sign in when the handler has no access service.
	DevAdmin identity.Principal
	// OnDevRefused is called with the subject of each dev person whose session
	// a server of another kind refuses. Nil means no call.
	OnDevRefused func(ctx context.Context, subject string)
	// Sealer seals the access cookie of each sign-in and opens it on each
	// request that the session cookie authenticated. Required.
	Sealer session.Sealer
	// StateSealer seals the request of each sign-in into the sign-in cookie at
	// the start and opens it at the callback. Required.
	StateSealer signinpath.RequestSealer
	// OnExchangeLimit is called for each callback that waits for a place at the
	// identity provider, and for each one that gets none. Nil means no call.
	OnExchangeLimit func(ExchangeLimit)
	// ChallengeSealer seals the challenge cookie of a passkey sign-in and opens it
	// at the end. Nil mounts no passkey sign-in route.
	ChallengeSealer signinchallenge.Sealer
	// Switch tells why a provider of the configuration is off. The list of the
	// sign-in providers shows it. Nil means that each one is on.
	Switch ProviderSwitch
}

// ProviderOffReason names why a provider of the configuration of the server
// signs no person in.
type ProviderOffReason string

// Values of ProviderOffReason.
const (
	// ProviderOn is the reason of a provider that is not off.
	ProviderOn ProviderOffReason = ""
	// ProviderOffNotRecorded is a provider whose issuer the server did not
	// record yet, because maintenance mode refuses the write.
	ProviderOffNotRecorded ProviderOffReason = "issuer-not-recorded"
	// ProviderOffChanged is a provider with another issuer in the store.
	ProviderOffChanged ProviderOffReason = "issuer-changed"
)

// ProviderSwitch tells whether a provider of the configuration is off.
type ProviderSwitch interface {
	// OffReason returns why the provider id is off, or ProviderOn.
	OffReason(id string) ProviderOffReason
}

// StoredProviders finds the sign-in providers that the API keeps.
type StoredProviders interface {
	// Provider returns the enabled stored provider id. It returns false
	// for an ID with no enabled stored provider, and an error when the
	// store fails. A provider that is stored and enabled, but whose method the
	// server cannot make, is session.ErrMethodUnavailable.
	Provider(ctx context.Context, id string) (SignInProvider, bool, error)
}

// signInState is the sign-in of a handler.
type signInState struct {
	service         *signinsvc.Service
	sessions        *session.Sessions
	limiter         CallbackLimiter
	passwords       SignInLimiter
	passkeys        PasskeyService
	enrollmentCodes EnrollmentCodeService
	totpEnrollment  TOTPEnrollmentService
	// passkeySignIn, passkeyBegins and passkeyFailures are the passkey
	// sign-in and its two budgets.
	passkeySignIn   PasskeySignInService
	passkeyBegins   PasskeyBudget
	passkeyFailures PasskeyBudget
	// secondFactorBegins is the budget of the starts of a passkey as a second
	// factor.
	secondFactorBegins PasskeyBudget
	// usedChallenges holds the challenges that an end of a passkey sign-in
	// named.
	usedChallenges *signinchallenge.Used
	secondFactor   SecondFactorService
	mfa            mfa.PolicySource
	stored         StoredProviders
	admin          *session.ProviderAdmin
	rebind         *dirrebind.Service
	// casAllowedRanges are the ranges that the answer of a CAS provider shows.
	casAllowedRanges []string
	// headerAllowedRanges are the ranges that the answer of a header provider shows.
	headerAllowedRanges []string
	providers           map[string]SignInProvider
	directories         StoredDirectories
	// passwordProviders are the password providers of the configuration,
	// by ID.
	passwordProviders map[string]PasswordProvider
	checker           *sessionauth.Checker
	devCode           *devcode.Code
	devAdmin          identity.Principal
	// sealer seals the access cookie of each sign-in.
	sealer session.Sealer
	// stateSealer seals the sign-in request cookie.
	stateSealer signinpath.RequestSealer
	// exchanges limits the token requests of the callbacks.
	exchanges *exchanges
	// challengeSealer seals the challenge cookie of a passkey sign-in.
	challengeSealer signinchallenge.Sealer
	// origins are the allowed origins of the console, and the first one is the
	// origin of the public URL. The records of a refused origin name it.
	origins []string
	// otherSite bounds the log lines of the sign-ins from another site.
	otherSite *otherSiteLog
	// methods finds the sign-in method of a session.
	methods sessionauth.StepMethods
	// configured is the switch of the providers of the configuration, or nil.
	configured ProviderSwitch
}

// offReason returns why the provider id of the configuration is off.
func (s *signInState) offReason(id string) ProviderOffReason {
	if s.configured == nil {
		return ProviderOn
	}

	return s.configured.OffReason(id)
}

// provider returns the sign-in provider id: a provider of the
// configuration, else an enabled stored provider. It returns false for an
// unknown ID.
func (s *signInState) provider(ctx context.Context, id string) (SignInProvider, bool, error) {
	if p, ok := s.providers[id]; ok {
		return p, true, nil
	}

	if s.stored == nil {
		return SignInProvider{
			Method:      nil,
			Header:      nil,
			ID:          "",
			DisplayName: "",
			Issuer:      "",
			ClientID:    "",
			Scopes:      nil,
			AutoCreate:  false,
			Stored:      nil,
		}, false, nil
	}

	p, ok, err := s.stored.Provider(ctx, id)
	if err != nil {
		return p, false, fmt.Errorf("find sign-in provider %q: %w", id, err)
	}

	return p, ok, nil
}

// newSignInState returns the sign-in of cfg, or nil when cfg is nil.
func newSignInState(cfg *SignIn, kind installation.Kind) (*signInState, error) {
	if cfg == nil {
		return nil, nil //nolint:nilnil // No sign-in is a valid configuration.
	}

	if err := checkSignInDependencies(cfg); err != nil {
		return nil, err
	}

	providers := make(map[string]SignInProvider, len(cfg.Providers))
	for i := range cfg.Providers {
		p := &cfg.Providers[i]
		if (p.Method == nil) == (p.Header == nil) {
			return nil, fmt.Errorf("%w: method of sign-in provider %q", ErrMissingDependency, p.ID)
		}

		providers[p.ID] = *p
	}

	passwordProviders, err := passwordProvidersOf(cfg)
	if err != nil {
		return nil, err
	}

	opts := []sessionauth.Option{sessionauth.WithSealer(cfg.Sealer), sessionauth.WithStepMethods(cfg.StepMethod)}
	if kind != installation.KindDev {
		opts = append(opts, sessionauth.RefuseDevSubjects(), sessionauth.OnDevRefused(cfg.OnDevRefused))
	}

	checker, err := sessionauth.New(cfg.Sessions, cfg.Origins, opts...)
	if err != nil {
		return nil, fmt.Errorf("session cookie check: %w", err)
	}

	return &signInState{
		exchanges:           newExchanges(cfg.OnExchangeLimit),
		service:             cfg.Service,
		sessions:            cfg.Sessions,
		casAllowedRanges:    cfg.CASAllowedRanges,
		headerAllowedRanges: cfg.HeaderAllowedRanges,
		limiter:             cfg.Limiter,
		passwords:           cfg.PasswordLimiter,
		passkeys:            cfg.Passkeys,
		passkeySignIn:       cfg.PasskeySignIn, passkeyBegins: cfg.PasskeyBeginLimiter,
		passkeyFailures:    cfg.PasskeyLimiter,
		secondFactor:       cfg.SecondFactor,
		usedChallenges:     signinchallenge.NewUsed(),
		secondFactorBegins: cfg.SecondFactorBeginLimiter,
		mfa:                cfg.MFA,
		stored:             cfg.Stored,
		admin:              cfg.Admin,
		rebind:             cfg.Rebind,
		providers:          providers,
		passwordProviders:  passwordProviders,
		checker:            checker,
		origins:            slices.Clone(cfg.Origins),
		otherSite:          &otherSiteLog{next: atomic.Int64{}},
		sealer:             cfg.Sealer,
		stateSealer:        cfg.StateSealer,
		challengeSealer:    cfg.ChallengeSealer,
		configured:         cfg.Switch,
		methods:            cfg.StepMethod,
		devCode:            cfg.DevCode,
		devAdmin:           cfg.DevAdmin,
		directories:        cfg.Directories,
		enrollmentCodes:    cfg.EnrollmentCodes,
		totpEnrollment:     cfg.TOTPEnrollment,
	}, nil
}

// checkSignInDependencies checks the services a configured sign-in needs.
func checkSignInDependencies(cfg *SignIn) error {
	if cfg.Sessions == nil {
		return fmt.Errorf("%w: sign-in sessions", ErrMissingDependency)
	}

	if cfg.Service == nil {
		return fmt.Errorf("%w: sign-in service", ErrMissingDependency)
	}

	// Defense in depth: NewHandler refuses a sign-in with no sealer first.
	// This check stays, so that a new caller of newSignInState cannot build a
	// sign-in that sets no access cookie, and it does not rely on NewHandler.
	if cfg.Sealer == nil {
		return fmt.Errorf("%w: sign-in sealer of the access cookie", ErrMissingDependency)
	}

	// Defense in depth: NewHandler refuses a sign-in with no state sealer first,
	// and this check does not rely on it.
	if cfg.StateSealer == nil {
		return fmt.Errorf("%w: sign-in sealer of the request cookie", ErrMissingDependency)
	}

	if cfg.Admin != nil && cfg.Rebind == nil {
		return fmt.Errorf("%w: rebind of the sign-in providers", ErrMissingDependency)
	}

	return nil
}

// signInRoutes returns the sign-in rows of the route table. No sign-in
// mounts no route.
func (h *Handler) signInRoutes() []Route {
	if h.signIn == nil {
		return nil
	}

	self := []identity.Action{identity.ActionCallerRead}

	return []Route{
		{
			Method: http.MethodGet, Path: signInPath, Scope: ScopePublic, Actions: nil, Resolve: nil,
			ActionsFor: nil, OpaqueDenial: false, Serve: h.startSignIn,
		},
		{
			Method: http.MethodGet, Path: callbackPath, Scope: ScopePublic, Actions: nil, Resolve: nil,
			ActionsFor: nil, OpaqueDenial: false, Serve: h.finishSignIn,
		},
		{
			Method: http.MethodGet, Path: sessionPath, Scope: ScopeAuthorized, Actions: self, Resolve: resolveCaller,
			ActionsFor: nil, OpaqueDenial: false, Serve: h.readSession,
		},
		{
			Method: http.MethodPost, Path: signOutPath, Scope: ScopeSignOut, Actions: self, Resolve: resolveCaller,
			ActionsFor: nil, OpaqueDenial: false, Serve: h.signOut,
		},
	}
}

// admitSignIn waits or refuses the request as the failure limit says.
func (h *Handler) admitSignIn(ctx context.Context) error {
	if h.signIn.limiter == nil {
		return nil
	}

	return h.signIn.limiter.Admit(ctx)
}

// failSignIn spends one unit of the sign-in budget of the address of the
// request. Each start of a sign-in spends one. A callback uses takeSignIn.
func (h *Handler) failSignIn(ctx context.Context) {
	if h.signIn.limiter != nil {
		h.signIn.limiter.Fail(ctx)
	}
}

// routeProvider returns the sign-in provider that the route of r names. It
// returns errUnknownProvider for an ID with no enabled provider. For a stored
// provider whose method the server cannot make, it writes a log line and an
// audit entry of the refused sign-in, and returns errProviderDown.
func (h *Handler) routeProvider(r *http.Request) (SignInProvider, error) {
	ctx, id := r.Context(), r.PathValue("provider")

	provider, ok, err := h.signIn.provider(ctx, id)

	switch {
	case errors.Is(err, session.ErrMethodUnavailable):
		h.logger.WarnContext(ctx, "sign-in provider cannot start", slog.String("provider", id),
			slog.String("error", err.Error()))
		h.recordSignInDenial(ctx, r, providerSignInRoute(id), causeProviderBuild, reasonProviderBuild)

		return provider, errProviderDown
	case err != nil:
		return provider, err
	case !ok:
		return provider, errUnknownProvider
	default:
		return provider, nil
	}
}

// startableProvider also checks the configured provider switch at sign-in start.
func (h *Handler) startableProvider(r *http.Request) (SignInProvider, error) {
	provider, err := h.routeProvider(r)
	if err != nil {
		return provider, err
	}

	// Defense in depth: the method reads the same switch at the start and at
	// the callback, and refuses too. This check stays so that the answer tells
	// that this server keeps the provider off, and it does not rely on the
	// method.
	if provider.Stored == nil && h.signIn.offReason(provider.ID) != ProviderOn {
		return provider, errProviderOff
	}

	return provider, nil
}

// startParams returns the query parameters of the start of a sign-in: whether it
// needs a new authentication, and the path of this server where the browser goes
// after it.
func startParams(r *http.Request) (bool, string, error) {
	fresh, err := freshParam(r)
	if err != nil {
		return false, "", err
	}

	returnPath := queryOf(r).Get("return")
	if returnPath == "" {
		returnPath = defaultReturnPath
	}

	if !session.ValidReturnPath(returnPath) {
		return false, "", errReturnPath
	}

	return fresh, returnPath, nil
}

// startSignIn seals a new sign-in request into the sign-in cookie, and sends
// the browser to the identity provider. The server stores nothing. The
// query parameter return names where the browser goes after the sign-in:
// a path of this server. Each start spends one unit of the sign-in budget
// of its address, whatever its result. The budget is not the one of the
// token lookups, so sign-ins never slow them.
func (h *Handler) startSignIn(w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object) {
	ctx := r.Context()

	if err := h.admitSignIn(ctx); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.failSignIn(ctx)

	provider, err := h.startableProvider(r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	fresh, returnPath, err := startParams(r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if provider.Header != nil {
		if fresh {
			// The proxy sends no proof of a new authentication. The server says so
			// and does not sign the person in without it.
			h.writeError(ctx, w, errHeaderFresh)

			return
		}

		h.headerSignIn(w, r, &provider, returnPath)

		return
	}

	h.redirectSignIn(w, r, &provider, fresh, returnPath)
}

// redirectSignIn seals the pending request before sending the browser to the provider.
func (h *Handler) redirectSignIn(
	w http.ResponseWriter, r *http.Request, provider *SignInProvider, fresh bool, returnPath string,
) {
	ctx := r.Context()

	state, err := session.NewSecret()
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	redirect, err := provider.Method.Begin(
		ctx,
		session.BeginInput{ProviderID: provider.ID, State: state.Reveal(), Fresh: fresh},
	)
	if err != nil {
		h.logger.WarnContext(ctx, "identity provider not available", slog.String("provider", provider.ID),
			slog.String("error", err.Error()))
		h.writeError(ctx, w, errProviderDown)

		return
	}

	// The request has a max_age only when the start sent one: a
	// fresh start of an OIDC provider sends max_age=0. A plain OAuth 2.0
	// provider has no such parameter.
	pending := redirect.Pending

	sealed, err := h.sealSignInRequest(ctx, session.Begin{
		State:      state,
		Method:     provider.Method.Kind(),
		Provider:   provider.ID,
		Nonce:      pending.Nonce,
		Verifier:   pending.Verifier,
		ReturnPath: returnPath,
		MaxAge:     0,
		HasMaxAge: pending.Fresh &&
			(provider.Method.Kind() == session.MethodOIDC || provider.Method.Kind() == session.MethodCAS),
	})
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	noStore(w)
	http.SetCookie(w, browserCookie(SignInCookie, sealed, session.RequestLifetime, http.SameSiteLaxMode))
	http.Redirect(w, r, redirect.URL, http.StatusFound)
}

// sealSignInRequest returns the value of the sign-in cookie of the request in.
func (h *Handler) sealSignInRequest(ctx context.Context, in session.Begin) (string, error) {
	claims, err := h.signIn.sessions.NewRequest(in)
	if err != nil {
		return "", fmt.Errorf("make the sign-in request: %w", err)
	}

	sealed, err := h.signIn.stateSealer.SealRequest(ctx, claims)
	if errors.Is(err, session.ErrInvalid) {
		// The request is valid, so only a return path whose bytes the encoding
		// makes longer, or that is not UTF-8, does not go into a cookie.
		return "", errReturnPath
	}

	if err != nil {
		return "", fmt.Errorf("seal the sign-in request: %w", err)
	}

	return sealed, nil
}

// exchange asks the method of provider for the person of the callback cb. The
// method sends the code to the identity provider, so a state gets one call only.
func (h *Handler) exchange(
	ctx context.Context, provider SignInProvider, cb session.Callback,
) (session.Assertion, error) {
	end, err := h.signIn.exchanges.begin(ctx, cb.Pending, h.signIn.sessions.Now())
	if err != nil {
		var none session.Assertion

		return none, err
	}

	defer end()

	// A refusal can name the person, so the assertion goes back with the error.
	a, err := provider.Method.Finish(ctx, cb)
	if err != nil {
		return a, fmt.Errorf("finish the sign-in: %w", err)
	}

	return a, nil
}

// takeSignIn admits a callback and takes one unit of the sign-in budget of its
// address. One start gives a cookie that works for 10 minutes, so without the
// unit an address could send many callbacks at once, and the server would call
// the identity provider for each of them.
func (h *Handler) takeSignIn(ctx context.Context) (*authgate.Unit, error) {
	if h.signIn.limiter == nil {
		return authgate.NewUnit(func() {}, func() {}), nil
	}

	return h.signIn.limiter.Take(ctx)
}

// finishSignIn is the callback of a sign-in: it parses the callback, calls
// the method of the provider, gives the result to the sign-in service, and
// answers. The service does the steps of a sign-in and writes the audit
// entry of each refusal.
func (h *Handler) finishSignIn(w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object) {
	ctx := r.Context()

	noStore(w)
	http.SetCookie(w, browserCookie(SignInCookie, "", -1, http.SameSiteLaxMode))

	unit, err := h.takeSignIn(ctx)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	defer unit.Release()
	provider, err := h.routeProvider(r)
	if err == nil && provider.Method == nil {
		// A provider of a trusted header sends nobody to this route.
		err = errUnknownProvider
	}

	if err != nil {
		if unit != nil {
			unit.Fail()
		}
		h.writeError(ctx, w, err)

		return
	}

	cb := h.parseCallback(r, provider)

	var assertion session.Assertion

	methodErr := cb.err
	if methodErr == nil {
		ctx = signinpath.WithRequestKey(ctx, cb.keyID)
		r = r.WithContext(ctx)
		assertion, methodErr = h.exchange(ctx, provider, cb.callback)
	}

	h.completeSignIn(w, r, &provider, &signInOutcome{
		unit: unit, err: methodErr, assertion: assertion, peer: netip.Addr{}, returnPath: cb.returnPath,
	})
}

// signInOutcome is what a sign-in method gave for a request: the Assertion or
// the error, the address of the connection for a trusted header, and the path
// where the browser goes next.
type signInOutcome struct {
	unit       *authgate.Unit
	err        error
	returnPath string
	peer       netip.Addr
	assertion  session.Assertion
}

// completeSignIn gives the outcome out of the method of provider to the sign-in
// service, and answers: the session cookie and the return path, or the error. A
// return path that is not a path of this server is a fault of the server: the
// answer is an internal error, and the audit log gets the refusal.
func (h *Handler) completeSignIn(
	w http.ResponseWriter, r *http.Request, provider *SignInProvider, out *signInOutcome,
) {
	ctx := r.Context()

	// Defense in depth: startParams checks the path at the start of a sign-in,
	// and the session service checks it again before it seals the request. This
	// check stays so that no caller and no damaged row can send the browser to
	// another host. It does not rely on the other two, and it runs before the
	// sign-in, so a refused path starts no session. It comes first on purpose,
	// also when the method gave an error: only a damaged row can bring such a
	// path here, and then the entry names the path and not the error of the method.
	if !session.ValidReturnPath(out.returnPath) {
		h.recordSignInDenial(ctx, r, providerSignInRoute(provider.ID), causeReturnPath, reasonReturnPath)
		h.writeError(ctx, w, errUnsafeReturnPath)

		return
	}

	res, err := h.signIn.service.Complete(ctx, &signinsvc.Request{
		MethodErr: out.err, Entry: signInEntry(r, "", session.ActionSignIn), Peer: out.peer,
		Provider: signinsvc.Provider{
			ID:             provider.ID,
			Kind:           provider.Kind(),
			AutoCreate:     provider.AutoCreate,
			Stored:         provider.Stored,
			AddressSetting: "",
		},
		Assertion: out.assertion,
	})
	if err != nil {
		h.answerSignInError(ctx, w, out.unit, err)

		return
	}

	http.SetCookie(w, sessionCookie(res.Secret.Reveal(), h.sessionLength(ctx, res.Session)))

	// The provider gives the time of an SSO step only when it proved it.
	how := sessionauth.SignInNoStep
	if res.AuthTimeKnown {
		how = sessionauth.SignInSSO
	}

	h.setAccessCookie(ctx, w, &res.Session, how)
	http.Redirect(w, r, out.returnPath, http.StatusSeeOther)
}

// answerSignInError counts the failure of the callback on unit and answers the
// error of the sign-in service. A refusal has its audit entry already.
func (h *Handler) answerSignInError(ctx context.Context, w http.ResponseWriter, unit *authgate.Unit, err error) {
	if errors.Is(err, session.ErrProviderDisabled) || errors.Is(err, session.ErrProviderNotFound) {
		// The provider was disabled or deleted after the lookup of this
		// callback: answer as for a start of a disabled provider.
		if unit != nil {
			unit.Fail()
		}
		h.writeError(ctx, w, errUnknownProvider)

		return
	}

	if errors.Is(err, errProviderBusy) {
		// The callback sent no token request and the person caused nothing, so the
		// budget of the address does not change.
		h.writeError(ctx, w, errSignInBusy)

		return
	}

	refusal, ok := errors.AsType[*signinsvc.RefusedError](err)
	if !ok {
		h.writeError(ctx, w, err)

		return
	}

	if unit != nil {
		unit.Fail()
	}

	if refusal.Answer == signinsvc.AnswerRefused {
		// The reason is safe to show: it names no code, token or state.
		h.writeError(ctx, w, signInRefusalError{reason: refusal.Reason})

		return
	}

	h.writeError(ctx, w, signInError(refusal.Reason))
}

// parsedCallback is what the parse of a callback gives: the input of the
// method, the return path of the sign-in request, and the error of the parse.
type parsedCallback struct {
	keyID      string
	err        error
	callback   session.Callback
	returnPath string
}

// warnUnopened logs why the sign-in cookie of a callback of the provider id did
// not open, when the cause can be the key ring. The answer and the audit entry
// are the ones of a hostile cookie, so only the log shows a key ring that fails.
// A forged cookie that names an unknown key gives the line too.
// The error holds no part of the cookie.
func (h *Handler) warnUnopened(ctx context.Context, id string, err error) {
	if errors.Is(err, session.ErrCookieMalformed) || errors.Is(err, session.ErrCookieOpen) ||
		errors.Is(err, session.ErrCookieExpired) {
		return
	}

	h.logger.WarnContext(ctx, "the sign-in request cookie does not open", slog.String("provider", id),
		slog.String("error", err.Error()))
}

// parseCallback copies the fields of the callback r of provider into a
// session.Callback. It opens the sign-in cookie, and checks the state of the
// query, the provider and the expiry against the request in it. A callback
// that does not belong to a request gives an error of the class
// session.ErrRequestBinding, which the sign-in service records. The method is
// not called for it.
func (h *Handler) parseCallback(r *http.Request, provider SignInProvider) parsedCallback {
	ctx := r.Context()
	q := queryOf(r)

	binding := func(why string) parsedCallback {
		return parsedCallback{
			keyID: "", err: fmt.Errorf("%w: %s", session.ErrRequestBinding, why),
			callback: session.Callback{
				Pending: nil, State: "", Code: "", Ticket: "", ProviderError: "", SAMLResponse: nil,
			},
			returnPath: defaultReturnPath,
		}
	}

	//nolint:forbidigo // An identity provider calls the sign-in callback, which is outside the description.
	cookie, err := r.Cookie(SignInCookie)
	if err != nil {
		return binding("the browser holds no sign-in request")
	}

	claims, keyID, err := h.signIn.stateSealer.OpenBoundRequest(ctx, cookie.Value, h.signIn.sessions.Now())
	if err != nil {
		h.warnUnopened(ctx, provider.ID, err)

		return binding("the sign-in request does not open or expired")
	}

	state, err := session.ParseSecret(q.Get("state"))
	if err != nil {
		return binding("the state does not match")
	}

	req, err := h.signIn.sessions.MatchRequest(claims, state, provider.ID)
	if err != nil {
		return binding("the sign-in request is not the one of the callback")
	}

	// Only a CAS server sends a ticket. A callback of another method keeps no
	// trace of the parameter.
	ticket := ""
	if provider.Kind() == session.MethodCAS {
		ticket = q.Get("ticket")
	}

	return parsedCallback{
		keyID: keyID, err: nil, returnPath: req.ReturnPath,
		callback: session.Callback{
			Pending: &session.PendingRedirect{
				StartedAt:   req.CreatedAt,
				ProviderID:  req.Provider,
				State:       state.Reveal(),
				StateDigest: claims.StateDigest,
				Nonce:       req.Nonce,
				Verifier:    req.Verifier,
				RequestID:   "",
				PrincipalID: "",
				SignInID:    "",
				Fresh:       req.HasMaxAge,
			},
			State: q.Get("state"), Code: q.Get("code"), Ticket: ticket, ProviderError: q.Get("error"),
			SAMLResponse: nil,
		},
	}
}

// sessionLength returns how long the session cookie of sess lives: until
// the maximum length of the current policy ends.
func (h *Handler) sessionLength(ctx context.Context, sess session.Session) time.Duration {
	limits := session.DefaultLimits()

	if h.sessions != nil {
		if policy, err := h.sessions.Policy(ctx); err == nil {
			limits = policy.Limits
		}
	}

	return time.Until(sess.CreatedAt.Add(limits.MaxLength))
}

// signInRefusalError is errSignInRefused with the reason of the refusal. The reason
// is safe to show.
type signInRefusalError struct{ reason string }

func (e signInRefusalError) Error() string { return errSignInRefused.Error() + ": " + e.reason }

// Unwrap returns errSignInRefused.
func (signInRefusalError) Unwrap() error { return errSignInRefused }

// signInEntry is the audit entry of a sign-in or a sign-out from the
// console.
func signInEntry(r *http.Request, subject, action string) audit.Entry {
	facts := requestfacts.Read(r, audit.ChannelConsole)

	return audit.Entry{
		At: time.Time{}, Namespace: "", Subject: subject, IDPSubject: "", TokenID: "", Action: action,
		Object: "", Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: facts.SourceIP(),
		UserAgent: facts.UserAgent(), Channel: facts.Channel(), Kind: "", Outcome: "",
		RequestID: facts.RequestID(), ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}

// sessionResponse is the console session of the caller on the wire.
// CSRFToken is the value of the X-Dustpan-CSRF header. FreshKind and FreshAt
// are the fresh fact of the access cookie of the request: the kind of the
// last fresh authentication of the sign-in and its time. An empty kind and
// a null time are no fact.
//
// Contract: never remove or rename these fields.
type sessionResponse struct {
	Subject     string  `json:"subject"`
	DisplayName string  `json:"displayName"`
	Provider    string  `json:"provider"`
	CreatedAt   string  `json:"createdAt"`
	AuthTime    string  `json:"authTime"`
	ExpiresAt   string  `json:"expiresAt"`
	CSRFToken   string  `json:"csrfToken"`
	FreshKind   string  `json:"freshKind"`
	FreshAt     *string `json:"freshAt"`
}

// readSession answers the console session of the caller and its CSRF
// value. A caller with an access token has no session: 404.
func (h *Handler) readSession(w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object) {
	ctx := r.Context()

	caller, ok := sessionFromRequest(r)
	if !ok {
		h.writeError(ctx, w, errNoSession)

		return
	}

	limits := session.DefaultLimits()

	if h.sessions != nil {
		policy, err := h.sessions.Policy(ctx)
		if err != nil {
			h.writeError(ctx, w, err)

			return
		}

		limits = policy.Limits
	}

	s := caller.Match.Session

	noStore(w)
	h.writeJSON(ctx, w, http.StatusOK, sessionResponse{
		Subject:     caller.Match.Owner.Subject,
		DisplayName: caller.Match.Owner.DisplayName,
		Provider:    s.Provider,
		CreatedAt:   s.CreatedAt.UTC().Format(time.RFC3339Nano),
		AuthTime:    s.AuthTime.UTC().Format(time.RFC3339Nano),
		ExpiresAt:   s.CreatedAt.Add(limits.MaxLength).UTC().Format(time.RFC3339Nano),
		CSRFToken:   session.CSRFValue(caller.Secret),
		FreshKind:   string(caller.Fresh.Kind),
		FreshAt:     optionalWireTime(caller.Fresh.At),
	})
}

// signOut ends the console session of the caller and clears its cookie. A
// caller with an access token has no session: 404.
func (h *Handler) signOut(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object) {
	ctx := r.Context()

	caller, ok := sessionFromRequest(r)
	if !ok {
		h.writeError(ctx, w, errNoSession)

		return
	}

	e := signInEntry(r, p.Subject, session.ActionSignOut)

	// The sign-out of a break-glass session is a request of the session too, and
	// its entry holds the reason as the others do. A stored reason that is not
	// valid stays out, so that it never keeps the session open.
	if caller.Match.Owner.BreakGlass {
		e.Reason, _ = caller.Match.Session.BreakGlassReason()
	}

	if err := h.signIn.sessions.SignOut(ctx, e, caller.Match.Owner.ID, caller.Match.Session.ID); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	http.SetCookie(w, sessionCookie("", -1))
	w.WriteHeader(http.StatusNoContent)
}

// sessionCaller is the console session that authenticated a request.
type sessionCaller = sessionauth.Caller

// sessionKey carries the sessionCaller of a request.
type sessionKey struct{}

// sessionFromRequest returns the console session that authenticated r,
// and false for a request with an access token.
func sessionFromRequest(r *http.Request) (sessionCaller, bool) {
	c, ok := r.Context().Value(sessionKey{}).(sessionCaller)

	return c, ok
}

// authenticateSession resolves the session cookie of r with the cookie
// check that every API of the console shares.
// scope is the scope of the route.
func (h *Handler) authenticateSession(r *http.Request, scope Scope) (identity.Principal, *sessionCaller, error) {
	if h.signIn == nil {
		return identity.Principal{}, nil, identity.ErrUnauthenticated
	}

	check := h.signIn.checker.Authenticate
	if scope == ScopeSignOut {
		check = h.signIn.checker.AuthenticateSignOut
	}

	p, caller, err := check(r)
	if err != nil {
		return identity.Principal{}, nil, err
	}

	return p, &caller, nil
}

// browserCookie returns a cookie of the console: Secure, HttpOnly, the
// SameSite mode that the caller gives, and Path=/, as the prefix __Host-
// needs. A negative maxAge deletes the cookie.
func browserCookie(name, value string, maxAge time.Duration, sameSite http.SameSite) *http.Cookie {
	seconds := int(maxAge / time.Second)
	if maxAge < 0 {
		seconds = -1
	}

	// Each mode is a constant in its own cookie, so the cookie never gets a
	// mode that the code does not name, and the mode is set once.
	if sameSite == http.SameSiteStrictMode {
		return &http.Cookie{
			Name: name, Value: value, Path: "/", MaxAge: seconds, Secure: true, HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
		}
	}

	return &http.Cookie{
		Name: name, Value: value, Path: "/", MaxAge: seconds, Secure: true, HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
}

// sessionCookie returns the session cookie of the console. It is SameSite=Strict,
// so the browser never sends it with a request that a page of another site
// starts. The sign-in cookie stays Lax: the return from the identity provider
// is a cross-site navigation that must carry it.
func sessionCookie(value string, maxAge time.Duration) *http.Cookie {
	return browserCookie(SessionCookie, value, maxAge, http.SameSiteStrictMode)
}

// noStore keeps a browser and a proxy from storing the answer.
func noStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
}

// classifySignIn maps the errors of the sign-in routes.
func classifySignIn(err error) (failure, bool) {
	switch {
	case errors.Is(err, errUnknownProvider):
		return fail(http.StatusNotFound, errUnknownProvider.Error()), true
	case errors.Is(err, errProviderDown):
		return fail(http.StatusBadGateway, errProviderDown.Error()), true
	case errors.Is(err, errReturnPath):
		return fail(http.StatusBadRequest, errReturnPath.Error()), true
	case errors.Is(err, errSignInFailed):
		return fail(http.StatusBadRequest, errSignInFailed.Error()), true
	case errors.Is(err, signinsvc.ErrRemovalAlertUnrecorded):
		return failCoded(
			http.StatusServiceUnavailable, errRemovalAlertUnrecorded.Error(), errcode.PrincipalRemovalAlertUnrecorded,
		), true
	case errors.Is(err, errNoSession), errors.Is(err, session.ErrEnded):
		return fail(http.StatusNotFound, errNoSession.Error()), true
	case errors.Is(err, errDevCode), errors.Is(err, errDevKind), errors.Is(err, errReauthenticate),
		errors.Is(err, errSignInRefused), errors.Is(err, errCSRF), errors.Is(err, errOtherSite):
		return fail(http.StatusForbidden, err.Error()), true
	case errors.Is(err, errFreshParam):
		return fail(http.StatusBadRequest, err.Error()), true
	case errors.Is(err, errUntrustedProxy):
		return failCoded(http.StatusUnauthorized, errUntrustedProxy.Error(), errcode.SignInUntrustedProxy), true
	case errors.Is(err, errHeaderFresh):
		return failCoded(http.StatusBadRequest, errHeaderFresh.Error(), errcode.SignInFreshUnsupported), true
	default:
		return fail(0, ""), false
	}
}

// reasonProviderBuild is the audit reason of a sign-in through a stored
// provider whose method the server cannot make.
const reasonProviderBuild = "sign-in provider cannot start: the server log holds the cause"

// signInKind is the kind of a sign-in route.
type signInKind string

// The kinds of the sign-in routes that refuse a request of another site.
const (
	signInKindPasskey      signInKind = "passkey"
	signInKindPassword     signInKind = "password"
	signInKindDevCode      signInKind = "dev-code"
	signInKindProvider     signInKind = "provider"
	signInKindOther        signInKind = "other"
	signInKindSecondFactor signInKind = "second-factor"
)

// signInRoute names a sign-in route in the audit log and in the limiter of the
// refusals. The kind is a part of the limiter key, so a configured provider with
// the ID "passkey" never shares a key with the passkey sign-in. provider is the
// ID of a provider of the configuration, and empty for every other kind.
type signInRoute struct {
	kind     signInKind
	actor    string
	provider string
}

// limiterCode returns the code of the route in the key of the limiter. The kind
// comes first, so that a cut of a long code cannot remove it.
func (s signInRoute) limiterCode() string {
	return "route:" + string(s.kind) + ":" + s.provider
}

// passkeySignInRoute returns the route of the sign-in with a passkey.
func passkeySignInRoute() signInRoute {
	return signInRoute{kind: signInKindPasskey, actor: signInWebauthnAuditActor, provider: ""}
}

// passwordSignInRoute returns the route of the sign-in with a password.
func passwordSignInRoute() signInRoute {
	return signInRoute{kind: signInKindPassword, actor: passwordSignInAuditActor, provider: ""}
}

// secondFactorSignInRoute returns the route of the second factor of a sign-in.
func secondFactorSignInRoute() signInRoute {
	return signInRoute{kind: signInKindSecondFactor, actor: secondFactorActor, provider: ""}
}

// devCodeSignInRoute returns the route of the sign-in with the code of the dev mode.
func devCodeSignInRoute() signInRoute {
	return signInRoute{kind: signInKindDevCode, actor: devCodeAuditActor, provider: ""}
}

// otherSignInRoute returns the route that stands for each provider that the server does
// not have, so that a caller opens no new key with the path.
func otherSignInRoute() signInRoute {
	return signInRoute{kind: signInKindOther, actor: otherProviderActor, provider: ""}
}

// providerSignInRoute returns the route of the configured provider id.
func providerSignInRoute(id string) signInRoute {
	return signInRoute{kind: signInKindProvider, actor: "sign-in:" + id, provider: id}
}

// reasonReturnPath is the audit reason of a sign-in whose return path is not a
// path of this server at the end of the sign-in.
const reasonReturnPath = "the return path of the sign-in is not a path of this server"

// errUnsafeReturnPath is the fault of a sign-in with such a path. It does not
// hold the path.
var errUnsafeReturnPath = errors.New("complete a sign-in: " + reasonReturnPath)
