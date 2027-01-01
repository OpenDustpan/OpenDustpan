// Package sessionauth checks the console session cookie of a request. Each
// HTTP adapter that the console calls uses one Checker, so the cookie, the
// origin check and the CSRF check are the same on every API.
//
// A request with the cookie must come from the site of the console: its
// Origin header, when present, must be an allowed origin, and without one
// the browser must not mark it as cross-site. A request with a method that
// can change state must also send the CSRF value of the session in the
// X-Dustpan-CSRF header. Both checks run before the store read.
package sessionauth

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/recheck"
	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/internal/requestid"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

const (
	// Cookie is the name of the session cookie. The prefix __Host- makes
	// the browser refuse a cookie that is not Secure, that has a Domain, or
	// whose Path is not "/".
	Cookie = apidesc.SessionCookie
	// AccessCookie is the sealed access cookie, which carries the fresh fact
	// of the sign-in.
	AccessCookie = apidesc.AccessCookie
	// CSRFHeader is the header that carries the CSRF value of the session.
	CSRFHeader = apidesc.CSRFHeader
)

// Errors of the cookie check. Each wraps identity.ErrDenied.
var (
	ErrOtherSite = fmt.Errorf("%w: a request with the session cookie comes from another site", identity.ErrDenied)
	ErrCSRF      = fmt.Errorf("%w: the X-Dustpan-CSRF header is missing or wrong", identity.ErrDenied)
)

// Errors of the check against login CSRF. The request carries no credential
// yet, so neither one is a denial of a principal.
var (
	// ErrSignInOtherSite reports a sign-in request that comes from another
	// site, by its Origin or its Sec-Fetch-Site header.
	ErrSignInOtherSite = errors.New("the sign-in request comes from another site")
	// ErrSignInMediaType reports a sign-in request whose body is not
	// application/json.
	ErrSignInMediaType = errors.New("the body of the sign-in request is not application/json")
)

// ErrEndedByTime reports a session that ended only because of its idle limit or
// its maximum length. It wraps identity.ErrUnauthenticated, so it authorizes
// nothing.
var ErrEndedByTime = fmt.Errorf("%w: the session ended by time", identity.ErrUnauthenticated)

// EndedError reports a session that authenticated the start of a request and is
// not valid at the end of its body: it ended, or its owner cannot sign in any
// more. It wraps identity.ErrUnauthenticated.
type EndedError struct{ cause error }

// Error implements error.
func (e *EndedError) Error() string {
	return "the session ended during the request: " + e.cause.Error()
}

// Unwrap returns the refusal of the second check.
func (e *EndedError) Unwrap() error { return e.cause }

// errNoSessions reports a Checker with no session service.
var errNoSessions = errors.New("sessionauth: no session service")

// Sessions checks the secret of a session. *session.Sessions meets it.
// Authenticate returns session.ErrUnauthenticated for an unknown, ended,
// idle or expired session, or a session of a disabled owner. It writes the
// audit entry e of the request when the session is of a break-glass account, and
// returns session.ErrRequestUnrecorded when it cannot. AuthenticateSignOut is
// Authenticate with no such entry, for the request that ends the session.
// AuthenticateAgain is the second check of a request that Authenticate let pass.
// It writes no entry at all: the caller writes the entry of its refusal.
type Sessions interface {
	Authenticate(ctx context.Context, secret session.Secret, e audit.Entry) (session.Match, error)
	AuthenticateSignOut(ctx context.Context, secret session.Secret, e audit.Entry) (session.Match, error)
	AuthenticateAgain(ctx context.Context, secret session.Secret) (session.Match, error)
}

// Checker checks the session cookie of a request.
type Checker struct {
	sessions Sessions
	origins  []string
	refuse   bool
	// onRefused is called with the subject of each dev person that refuse
	// turns away. Nil means no call.
	onRefused func(ctx context.Context, subject string)
	// sealer opens the access cookie. Nil gives no fresh fact.
	sealer session.Sealer
	// stepRule is the rule of built-in MFA for a fresh step, or nil.
	stepRule StepRule
	// methods finds the sign-in method of a session. See WithStepMethods.
	methods StepMethods
}

// Option changes a Checker.
type Option func(*Checker)

// RefuseDevSubjects makes the Checker refuse the session of a person whose
// subject starts with principal.DevSubjectPrefix. A server that is not of
// the kind dev sets it, so a session that a restored dev database holds
// authenticates nothing.
func RefuseDevSubjects() Option {
	return func(c *Checker) { c.refuse = true }
}

// WithSealer makes the Checker open the access cookie with s, after the
// stored session authenticated the request, for its fresh fact.
func WithSealer(s session.Sealer) Option {
	return func(c *Checker) { c.sealer = s }
}

// OnDevRefused makes the Checker call f with the subject of each dev person
// whose session it refuses (see RefuseDevSubjects). f returns within a bounded
// time, and it must not put the cookie or any request data in a record.
func OnDevRefused(f func(ctx context.Context, subject string)) Option {
	return func(c *Checker) { c.onRefused = f }
}

// New returns a Checker that checks sessions with sessions and lets a
// request with the cookie come from origins.
func New(sessions Sessions, origins []string, opts ...Option) (*Checker, error) {
	if sessions == nil {
		return nil, errNoSessions
	}

	c := &Checker{
		sessions:  sessions,
		origins:   slices.Clone(origins),
		refuse:    false,
		onRefused: nil,
		sealer:    nil,
		stepRule:  nil,
		methods:   nil,
	}
	for _, opt := range opts {
		opt(c)
	}

	return c, nil
}

// Caller is the console session that authenticated a request, and its
// secret, from which the CSRF value comes. Fresh is the fresh fact of the
// access cookie that belongs to the session, and Access its claims; Fresh is
// zero and Access nil when the request has no such cookie.
type Caller struct {
	Access *session.AccessClaims
	Match  session.Match
	Secret session.Secret
	Fresh  FreshFact
	// checker is the Checker that authenticated the session.
	checker *Checker
}

// SignIn returns the sign-in of the session of c.
func (c *Caller) SignIn() SignIn {
	return SignIn{
		At: c.Match.Session.AuthTime, Provider: c.Match.Session.Provider, Fresh: c.Fresh, Owner: c.Match.Owner,
		checker: c.checker,
	}
}

// Authenticate resolves the session cookie of r to its owner. A nil Checker,
// a request with no cookie or a cookie of the wrong form, and a session
// that Sessions refuses return identity.ErrUnauthenticated. A session that ended
// only by time returns ErrEndedByTime, which wraps it. A request from
// another site returns ErrOtherSite, and a missing or wrong CSRF value on a
// method that can change state returns ErrCSRF. The returned principal is
// not an administrator and has no token ID.
//
// Each request of a break-glass session has its audit entry when Authenticate
// returns with no error. An entry that the server cannot write returns
// session.ErrRequestUnrecorded: answer 503 and do no work.
//
// The check runs again after the last byte of the body of r, see package recheck.
// A refusal then is an EndedError.
func (c *Checker) Authenticate(r *http.Request) (identity.Principal, Caller, error) {
	if c == nil {
		return c.resolve(r, nil)
	}

	p, caller, err := c.resolve(r, c.sessions.Authenticate)
	if err != nil {
		return p, caller, err
	}

	// Defense in depth: the session service writes the entry of the request and
	// refuses the request when it cannot. This check stays so that a session
	// service that skips the entry never lets a break-glass session act; it does
	// not rely on that service.
	if caller.Match.Owner.BreakGlass && !caller.Match.RequestRecorded {
		var none Caller

		return identity.Principal{}, none, fmt.Errorf("%w: %w", session.ErrRequestUnrecorded, namespace.ErrUnavailable)
	}

	recheck.Add(r.Context(), recheck.Check{
		Repeat: func() error { return c.repeat(r) },
		Denied: nil, Caller: p, Action: session.ActionAuthenticate,
		Object: session.FullRef(caller.Match.Owner.ID, caller.Match.Session.ID),
		Reason: "",
	})

	return p, caller, nil
}

// AuthenticateSignOut is Authenticate for the route that ends the session of
// the caller, and for no other route. A break-glass session passes with no
// entry of the request, so that a person can end it while the server cannot
// write one: the end of the session writes its own entry. It has no second check
// after the body: the request can only end the session that it names.
func (c *Checker) AuthenticateSignOut(r *http.Request) (identity.Principal, Caller, error) {
	if c == nil {
		return c.resolve(r, nil)
	}

	return c.resolve(r, c.sessions.AuthenticateSignOut)
}

// requestEntry returns the facts of r for the audit entry of a request of a
// break-glass session. The route is the pattern of the route table, so the
// entry holds no value of the path or the query. The channel is the console:
// the session cookie signed the request in.
func requestEntry(r *http.Request) audit.Entry {
	facts := requestfacts.Read(r, audit.ChannelConsole)

	return audit.Entry{
		At: time.Time{}, Namespace: "", Subject: "", IDPSubject: "", TokenID: "", Action: "", Object: "",
		Version: "", ValuePath: "", ValueCount: nil,
		Changes: []audit.Change{
			{Key: session.ChangeMethod, Old: nil, New: r.Method, Layer: "", TakesEffect: ""},
			{
				Key: session.ChangeRoute, Old: nil, New: requestid.RouteFromContext(r.Context()), Layer: "",
				TakesEffect: "",
			},
		},
		SourceIP: facts.SourceIP(), UserAgent: facts.UserAgent(), Channel: facts.Channel(), Kind: "", Outcome: "",
		RequestID: facts.RequestID(), ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0,
		PrincipalKind: "", JobID: "", Reason: "", Origin: nil,
	}
}

// Now returns the time of the clock of the session service, or the system
// time when the service has no clock of its own.
func (c *Checker) Now() time.Time {
	if c != nil {
		if clock, ok := c.sessions.(interface{ Now() time.Time }); ok {
			return clock.Now()
		}
	}

	return time.Now().UTC()
}

// SignInFromBody returns nil when a sign-in that starts a session from the
// body of r may come from where it comes from. It is the check against login
// CSRF: another site must not sign the browser of a visitor in to an account
// of the attacker. The request has no session cookie yet, so Authenticate
// does not check it. The route calls this check before any store or
// directory call, and refuses a request that fails it.
//
//   - The Origin header, when present, must be an allowed origin. "null" is
//     not one.
//   - The Sec-Fetch-Site header, when present, must not be cross-site.
//   - The media type of the body must be application/json. A form of another
//     site can send only text/plain, application/x-www-form-urlencoded or
//     multipart/form-data without a CORS preflight, and the server answers
//     no preflight.
//   - None of these headers may be there more than one time. The check would
//     read the first value only. A browser sends each one time.
//
// It returns ErrSignInMediaType for the media type, and ErrSignInOtherSite for
// the two other headers. A request with neither header comes from a client that is not a browser,
// for example curl, and passes when its media type is JSON. A nil Checker
// refuses every request: SignInFromOrigin refuses it.
func (c *Checker) SignInFromBody(r *http.Request) error {
	if err := c.SignInFromOrigin(r); err != nil {
		return err
	}

	if repeated(r, "Content-Type") {
		return ErrSignInMediaType
	}

	mediaType, _, err := mime.ParseMediaType(apidesc.Header(r, "Content-Type"))
	if err != nil || mediaType != jsonMediaType {
		return ErrSignInMediaType
	}

	return nil
}

// SignInFromOrigin returns nil when a sign-in step that takes no body may come
// from where it comes from. It is the part of SignInFromBody that does not
// read the media type: the start of a passkey sign-in takes no body, so a
// client can send it with no Content-Type.
//
//   - The Origin header, when present, must be an allowed origin. "null" is
//     not one.
//   - The Sec-Fetch-Site header, when present, must not be cross-site.
//   - Neither header may be there more than one time.
//
// Each refusal is ErrSignInOtherSite. A nil Checker refuses every request.
func (c *Checker) SignInFromOrigin(r *http.Request) error {
	// Fail closed: a route that has no checker refuses the sign-in.
	if c == nil {
		return ErrSignInOtherSite
	}

	if repeated(r, "Origin") || repeated(r, "Sec-Fetch-Site") {
		return ErrSignInOtherSite
	}

	if origin := apidesc.Header(r, "Origin"); origin != "" && !slices.Contains(c.origins, origin) {
		return ErrSignInOtherSite
	}

	if apidesc.Header(r, "Sec-Fetch-Site") == "cross-site" {
		return ErrSignInOtherSite
	}

	return nil
}

// repeated reports whether r has the header name more than one time, also with
// no text or with the same text.
func repeated(r *http.Request, name string) bool {
	return len(apidesc.HeaderValues(r, name)) > 1
}

// jsonMediaType is the only media type of the body of a sign-in.
const jsonMediaType = "application/json"

// refuseOwner returns identity.ErrUnauthenticated, wrapped, for the owner of a
// session that no session can act as. A dev person is refused when the Checker
// has the option RefuseDevSubjects. The namespace service principal is refused
// for each kind of installation: the sign-in refuses its subject too. So is a
// housekeeping principal and a service principal of a namespace.
func (c *Checker) refuseOwner(ctx context.Context, subject string) error {
	if c.refuse && principal.IsDevSubject(subject) {
		if c.onRefused != nil {
			c.onRefused(ctx, subject)
		}

		return fmt.Errorf("%w: a session of a dev person is not valid on this installation",
			identity.ErrUnauthenticated)
	}

	if identity.IsNamespaceServiceSubject(subject) {
		return fmt.Errorf("%w: a session cannot act as the namespace service principal", identity.ErrUnauthenticated)
	}

	// Defense in depth: the sign-in refuses a housekeeping subject, and the
	// authenticator chain refuses it too. This check stays so that a session
	// row of a restore or of another version never acts as a housekeeping
	// principal.
	if principal.IsHousekeepingSubject(subject) {
		return fmt.Errorf("%w: a session cannot act as a housekeeping principal: %w", identity.ErrUnauthenticated,
			principal.ErrHousekeepingPrincipal)
	}

	// Defense in depth: the sign-in refuses the subject of a service principal
	// of a namespace too. This check stays so that a session row of a restore
	// never acts as such a principal, and it does not rely on the sign-in.
	if principal.IsNamespaceSubject(subject) {
		return fmt.Errorf("%w: a session cannot act as a service principal of a namespace",
			identity.ErrUnauthenticated)
	}

	return nil
}

// sameSite reports whether a request with the session cookie may come from
// where it comes from: its Origin header, when present, must be an allowed
// origin. Without one, a method that can change state must have
// Sec-Fetch-Site: same-origin, so a request with no Fetch Metadata is
// refused. Without one, a method that cannot change state passes unless the
// browser marks it as cross-site. A request with one of the two headers more
// than one time is refused.
func (c *Checker) sameSite(r *http.Request) bool {
	if repeated(r, "Origin") || repeated(r, "Sec-Fetch-Site") {
		return false
	}

	if origin := apidesc.Header(r, "Origin"); origin != "" {
		return slices.Contains(c.origins, origin)
	}

	site := apidesc.Header(r, "Sec-Fetch-Site")
	if changesState(r.Method) {
		return site == "same-origin"
	}

	return site != "cross-site"
}

// changesState reports whether a request with method can change state:
// every method other than GET, HEAD and OPTIONS.
func changesState(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	default:
		return true
	}
}

// sessionKey marks the context of a request that the session cookie
// authenticated.
type sessionKey struct{}

// WithSession returns ctx marked as the context of a request that the
// session cookie authenticated, with the sign-in in of that session. The
// sign-in is an argument so that no caller marks a session without it: the
// refusal of an old sign-in names its path from this value. ctx also carries
// the channel of the console, so an audit entry that a service writes for the
// request names it.
func WithSession(ctx context.Context, in SignIn) context.Context {
	ctx = audit.WithChannel(context.WithValue(ctx, sessionKey{}, true), audit.ChannelConsole)

	return WithSignIn(ctx, in)
}

// FromSession reports whether WithSession marked ctx.
func FromSession(ctx context.Context) bool {
	marked, ok := ctx.Value(sessionKey{}).(bool)

	return ok && marked
}

// AuditChannel returns the audit channel of r: ChannelConsole for a request
// that the session cookie signed in, else the channel that the client
// declares in the header named header.
func AuditChannel(r *http.Request, header string) audit.Channel {
	if FromSession(r.Context()) {
		return audit.ChannelConsole
	}

	return audit.NormalizeChannel(apidesc.Header(r, header))
}

// SignIn is the authentication at the identity provider of the session
// that signed a request in: the time, and the provider that a new sign-in
// asks.
type SignIn struct {
	At       time.Time
	Provider string
	// Fresh is the fresh fact of the access cookie of the session, and Owner
	// is the person that owns the session. The rule of built-in MFA reads them.
	Fresh FreshFact
	Owner session.Owner
	// checker finds the sign-in method of Provider. A SignIn that no Checker
	// made has none.
	checker *Checker
}

// signInKey carries the SignIn of the session of a request.
type signInKey struct{}

// WithSignIn returns ctx with the sign-in of the session of the request.
func WithSignIn(ctx context.Context, in SignIn) context.Context {
	return context.WithValue(ctx, signInKey{}, in)
}

// SignInFrom returns the SignIn that WithSession or WithSignIn set, and false for a context
// that has none, for example the context of a request with an access token.
func SignInFrom(ctx context.Context) (SignIn, bool) {
	in, ok := ctx.Value(signInKey{}).(SignIn)

	return in, ok
}

// Fresh reports whether a sign-in at authTime is recent enough at now: its
// age is at most window. A sign-in after now has a negative age, for example
// when the clock steps back, and is never fresh. A window of 0 asks for a
// fresh authentication at each step, so no sign-in passes: no value turns
// the check off.
func Fresh(now, authTime time.Time, window time.Duration) bool {
	if window == 0 {
		return false
	}

	age := now.Sub(authTime)

	return age >= 0 && age <= window
}

// freshFact opens the access cookie of r and binds it to the stored session
// m. A missing, malformed, expired, forged or unbound cookie gives the zero
// claims and the zero fact, never an error: the request keeps the refusals of
// a request with no fact.
func (c *Checker) freshFact(r *http.Request, m *session.Match) (*session.AccessClaims, FreshFact) {
	var noFact FreshFact

	if c.sealer == nil {
		return nil, noFact
	}

	raw, found := apidesc.Cookie(r, AccessCookie)
	if !found {
		return nil, noFact
	}

	now := c.Now()

	claims, err := c.sealer.OpenAccess(r.Context(), raw, now)
	if err != nil {
		return nil, noFact
	}

	fact := BindFact(claims, *m, now)

	// Defense in depth: BindFact compares the session ID and the principal.
	// This check stays, so that the claims of a cookie of another session
	// never reach a re-issue, and it does not rely on BindFact.
	if claims.SignInID != m.Session.ID || claims.PrincipalID != m.Session.PrincipalID {
		return nil, noFact
	}

	return &claims, fact
}

// sessionLookup answers the session of a secret for the request of an entry.
type sessionLookup func(ctx context.Context, secret session.Secret, e audit.Entry) (session.Match, error)

// repeat is the second check of the session of r. It writes no entry.
func (c *Checker) repeat(r *http.Request) error {
	_, _, err := c.resolve(r, func(ctx context.Context, secret session.Secret, _ audit.Entry) (session.Match, error) {
		return c.sessions.AuthenticateAgain(ctx, secret)
	})
	if errors.Is(err, identity.ErrUnauthenticated) {
		return &EndedError{cause: err}
	}

	return err
}

// resolve resolves the session cookie of r to its owner with lookup. It is the
// common part of Authenticate and AuthenticateSignOut.
func (c *Checker) resolve(r *http.Request, lookup sessionLookup) (identity.Principal, Caller, error) {
	var none Caller

	if c == nil {
		return identity.Principal{}, none, identity.ErrUnauthenticated
	}

	value, found := apidesc.Cookie(r, Cookie)
	if !found {
		return identity.Principal{}, none, identity.ErrUnauthenticated
	}

	secret, err := session.ParseSecret(value)
	if err != nil {
		return identity.Principal{}, none, identity.ErrUnauthenticated
	}

	if !c.sameSite(r) {
		return identity.Principal{}, none, ErrOtherSite
	}

	if changesState(r.Method) && !session.CheckCSRF(secret, apidesc.Header(r, CSRFHeader)) {
		return identity.Principal{}, none, ErrCSRF
	}

	m, err := lookup(r.Context(), secret, requestEntry(r))
	if ended, ok := errors.AsType[session.EndedByTimeError](err); ok {
		// An owner that no session can act as gets the refusal of an active session.
		if refuseErr := c.refuseOwner(r.Context(), ended.Subject); refuseErr != nil {
			return identity.Principal{}, none, refuseErr
		}

		return identity.Principal{}, none, fmt.Errorf("%w: %w", ErrEndedByTime, err)
	}

	if errors.Is(err, session.ErrUnauthenticated) {
		return identity.Principal{}, none, fmt.Errorf("%w: %w", identity.ErrUnauthenticated, err)
	}

	if err != nil {
		return identity.Principal{}, none, fmt.Errorf("check session: %w", err)
	}

	if refuseErr := c.refuseOwner(r.Context(), m.Owner.Subject); refuseErr != nil {
		return identity.Principal{}, none, refuseErr
	}

	p := identity.Principal{
		TemporaryAdministrator: false,
		TemporaryExpiresAt:     time.Time{},
		Subject:                m.Owner.Subject, DisplayName: m.Owner.DisplayName, Admin: false, TokenID: "",
		TokenExpiresAt: time.Time{},
		Kind:           identity.KindPerson,
		Credential:     identity.CredentialSession,
		JobID:          "",
	}

	access, fresh := c.freshFact(r, &m)

	return p, Caller{Match: m, Secret: secret, Access: access, Fresh: fresh, checker: c}, nil
}
