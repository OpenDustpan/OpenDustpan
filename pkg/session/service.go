package session

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"maps"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/notify"
)

// Audit actions of a session. They are not authorization actions: a
// sign-in and a sign-out need no grant.
const (
	// ActionSignIn is the action of a sign-in, of the principal that a
	// first sign-in makes, and of a refused sign-in.
	ActionSignIn = "session:sign-in"
	// ActionSignOut is the action of a sign-out.
	ActionSignOut = "session:sign-out"
	// ActionRenew is the action of a renewal of a session after its person
	// changed a credential.
	ActionRenew = "session:renew"
	// ActionAuthenticate is the audit action of a session that ended before the
	// server read the complete body of a request. No role holds it.
	ActionAuthenticate = "session:authenticate"
	// ActionGenerationBumped is the action of a bump of the session
	// generation of a person. Its changes name the cause and the new
	// generation.
	ActionGenerationBumped = "session:generation-bumped"
	// ActionBreakGlassLimitUnread is the action of the entry of a failed read
	// of the limit of a break-glass session. The check of the session failed
	// closed.
	ActionBreakGlassLimitUnread = "session:break-glass-limit-unread"
	// ActionBreakGlassRequest is the action of the entry of one request of a
	// break-glass session. The outcome success says that the session
	// authenticated the request, not that the request changed something. The
	// outcome denied says that the session was refused.
	ActionBreakGlassRequest = "session:break-glass-request"
)

// TouchEvery is how often a use of a session records its last use. The
// idle limit is exact to about this period.
const TouchEvery = time.Minute

// ErrUnauthenticated reports a secret that names no session that can
// authenticate: no session, a session that ended, is idle or expired, or a
// session of a disabled principal.
var ErrUnauthenticated = errors.New("session is not valid")

// EndedByTimeError reports a session that ended only because of its idle limit
// or its maximum length. It wraps ErrUnauthenticated. Subject is the subject of
// the owner, so that a caller that refuses some owners can refuse them here too.
type EndedByTimeError struct {
	Subject string
	Status  Status
}

// Error names the limit that ended the session, and never the owner.
func (e EndedByTimeError) Error() string { return ErrUnauthenticated.Error() + ": " + string(e.Status) }

// Unwrap returns ErrUnauthenticated.
func (EndedByTimeError) Unwrap() error { return ErrUnauthenticated }

// InactivityRule answers whether the user account of the owner o of a
// session is past the inactivity period of p at now, by the rule that also
// refuses an access token of that account: the account disable is on, the
// period is not zero, o is a person that is not a break-glass account, and
// o.ActiveAt is at or before now minus the period. The policy p comes from
// the session lookup.
type InactivityRule interface {
	AccountInactive(o Owner, p AccountPolicy, now time.Time) bool
}

// SessionsConfig holds the dependencies of a Sessions service. Store is
// required. A nil Inactivity applies no inactivity rule. A nil Now uses
// time.Now.
type SessionsConfig struct {
	Store Store
	// Providers creates the sessions of the stored sign-in providers. It
	// may be nil when no provider is stored; a Start with Stored then
	// fails with ErrMissingDependency.
	Providers  ProviderSessionStore
	Inactivity InactivityRule
	Now        func() time.Time
}

// Sessions starts, checks and ends console sessions. It also makes and checks
// the sign-in request, which the browser keeps sealed.
type Sessions struct {
	store      Store
	providers  ProviderSessionStore
	inactivity InactivityRule
	now        func() time.Time
	// breakGlass reads the limit of a break-glass session. Nil means
	// DefaultBreakGlassMaxLength.
	breakGlass BreakGlassLimit
	// breakGlassFailed records a failed read of breakGlass.
	breakGlassFailed func(ctx context.Context, err error)
	// recordRequest records a request of a break-glass session. Nil refuses
	// each of them.
	recordRequest func(ctx context.Context, e audit.Entry) error
	// recordRefused records a refused request of a break-glass session.
	recordRefused func(ctx context.Context, e audit.Entry)
	// requestUnnamed logs a request of a break-glass session whose entry names no
	// method or route.
	requestUnnamed func(ctx context.Context)
}

// NewSessions returns a Sessions service. It returns ErrMissingDependency
// when cfg has no store.
func NewSessions(cfg SessionsConfig) (*Sessions, error) {
	if cfg.Store == nil {
		return nil, fmt.Errorf("%w: session store", ErrMissingDependency)
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	return &Sessions{
		store: cfg.Store, providers: cfg.Providers, inactivity: cfg.Inactivity, now: now,
		breakGlass: nil, breakGlassFailed: nil, recordRequest: nil, recordRefused: nil,
		requestUnnamed: nil,
	}, nil
}

// Now returns the time of the clock of the service, in UTC, to the
// millisecond that a store keeps.
func (s *Sessions) Now() time.Time {
	return s.now().UTC().Truncate(time.Millisecond)
}

// Start names a new session. AuthTime is the time of the authentication at
// the identity provider; a time after the start of the session takes the
// start. Stored is what the sign-in read of the stored provider Provider, or nil
// for a provider that is not stored. When Stored is non-nil, ProviderSessionStore
// compares it with the provider in the same write that creates the session.
// Generation is the session generation of the principal
// that the sign-in read in the same read as the credential, or 0 to take the
// stored generation in the write that stores the session. A generation that
// is not the stored one makes Start fail with ErrGenerationChanged.
type Start struct {
	AuthTime    time.Time
	PrincipalID string
	Provider    string
	SourceIP    string
	UserAgent   string
	Generation  uint64
	Stored      *ProviderConfig
	// Reason is the text that the person typed at the sign-in of a break-glass
	// account. The stored session keeps it, and the audit entry of each request
	// of the session holds it. It is empty for every other sign-in.
	Reason string
	// Alert is a notification that the store appends to the outbox of the
	// installation in the same transaction as the session: both commit, or
	// neither. Start sets its object, its object ID and its dedupe key from
	// the new session. Nil means no alert. A Start with an alert and a store
	// that cannot write one fails with ErrMissingDependency, and writes no
	// session. It cannot be used with Stored.
	Alert *notify.Notification
}

// AlertStore is the part of a Store that starts a session and an alert in one
// transaction. The stores of SQLite and PostgreSQL meet it.
type AlertStore interface {
	// CreateSessionWithAlert is CreateSession, and it appends n to the
	// outbox of audit.ServerScope in the same transaction. A notification
	// that fails validation, or that is not in audit.ServerScope, returns
	// notify.ErrInvalid and changes nothing, no session included. A
	// notification with the dedupe key of a stored one is skipped, as
	// everywhere else in the outbox.
	CreateSessionWithAlert(
		ctx context.Context, s Session, d Digest, e audit.Entry, n notify.Notification,
	) (Session, error)
}

// Start begins a session for in and returns it, as the store holds it, with its
// secret. The generation is the stored one, also when in names none. e is the
// entry of the caller; Start sets its time, scope, kind, outcome and
// object. It returns the errors of Store.CreateSession, or of
// ProviderSessionStore.CreateProviderSession when in.Stored is not nil.
func (s *Sessions) Start(ctx context.Context, e audit.Entry, in Start) (Session, Secret, error) {
	secret, err := NewSecret()
	if err != nil {
		return Session{}, Secret{}, err
	}

	at := s.Now()

	authTime := in.AuthTime.UTC().Truncate(time.Millisecond)
	if authTime.IsZero() || authTime.After(at) {
		authTime = at
	}

	sess := Session{
		CreatedAt:    at,
		LastSeenAt:   at,
		AuthTime:     authTime,
		EndedAt:      time.Time{},
		ID:           NewID(),
		PrincipalID:  in.PrincipalID,
		Provider:     in.Provider,
		EndReason:    "",
		SignInReason: in.Reason,
		SourceIP:     in.SourceIP,
		UserAgent:    in.UserAgent,
		Generation:   in.Generation,
	}

	if invalidErr := sess.Validate(); invalidErr != nil {
		return Session{}, Secret{}, invalidErr
	}

	change := entry(e, at, FullRef(in.PrincipalID, sess.ID))

	stored, err := s.create(ctx, in, sess, DigestOf(secret), change)
	if err != nil {
		return Session{}, Secret{}, fmt.Errorf("start session: %w", err)
	}

	// Defense in depth: a store never answers a session with no generation, and
	// the sealer refuses to make an access cookie for one. This check stays so
	// that a store that forgets the generation stops the sign-in here. It does
	// not rely on them. The stored session stays, but nobody gets its secret.
	if stored.Generation == 0 {
		return Session{}, Secret{}, fmt.Errorf("start session: %w", errNoGeneration)
	}

	return stored, secret, nil
}

// Renew gives the session old a new secret and the generation that a change of
// a credential of its person wrote, and returns both. The session keeps its
// ID, its start and its sign-in time, so its deadlines do not move. e is the
// entry of the caller; Renew sets its time, scope, kind, outcome and object.
// It returns the errors of Store.RenewSession: a session that ended in the
// meantime stays ended.
func (s *Sessions) Renew(ctx context.Context, e audit.Entry, old Session, generation uint64) (Session, Secret, error) {
	secret, err := NewSecret()
	if err != nil {
		return Session{}, Secret{}, err
	}

	// Defense in depth: the store validates the renewal too. This check stays
	// so that no store takes a renewal with no generation.
	if err := old.ValidateRenewal(generation); err != nil {
		return Session{}, Secret{}, err
	}

	change := entry(e, s.Now(), FullRef(old.PrincipalID, old.ID))
	if err := s.store.RenewSession(ctx, old, generation, DigestOf(secret), change); err != nil {
		return Session{}, Secret{}, fmt.Errorf("renew session: %w", err)
	}

	old.Generation = generation

	return old, secret, nil
}

// Authenticate returns the session with the secret and its owner when the
// session can authenticate at the time of the clock: it has not ended, is
// not idle or expired under the current policy, and its owner is a person
// who is not disabled and whose account is not past the inactivity period.
// The policies come from the same read as the session. It records the use
// at most once in TouchEvery. It returns ErrUnauthenticated otherwise, and
// then records no use. The error is an EndedByTimeError when time is the only
// cause: a session that ended for another cause too does not get it.
//
// e holds the facts of the request: the source address, the user agent, the
// channel, the request ID, and the changes ChangeMethod and ChangeRoute, in
// this order. For a session of a break-glass account, Authenticate writes the
// audit entry of the request through SetRequestRecorder before it answers, and
// it returns an error that wraps ErrRequestUnrecorded when that write fails. A
// break-glass session with no stored reason returns ErrUnauthenticated. A
// refused break-glass session leaves a denied entry.
func (s *Sessions) Authenticate(ctx context.Context, secret Secret, e audit.Entry) (Match, error) {
	return s.resolve(ctx, secret, &e, s.admitRequest)
}

// AuthenticateSignOut is Authenticate for the request that ends the session,
// and for no other request. It writes no entry of the request and needs no
// stored reason, so that a person can end a session while the server cannot
// write an entry. The end of the session writes its own entry.
func (s *Sessions) AuthenticateSignOut(ctx context.Context, secret Secret, e audit.Entry) (Match, error) {
	return s.resolve(ctx, secret, &e, admitSignOut)
}

// AuthenticateAgain is the second check of a request that Authenticate let pass
// before, for example after the last byte of its body. It applies the same rules,
// and it writes no audit entry: Authenticate wrote the entry of the request, and
// the caller writes the entry of a refusal here.
func (s *Sessions) AuthenticateAgain(ctx context.Context, secret Secret) (Match, error) {
	return s.resolve(ctx, secret, nil, admitAgain)
}

// SignOut ends the session id with the reason ReasonSignOut. e is the
// entry of the caller; SignOut sets its time, scope, kind, outcome and
// object. It returns the errors of Store.EndSession.
func (s *Sessions) SignOut(ctx context.Context, e audit.Entry, principalID, id string) error {
	at := s.Now()

	if err := s.store.EndSession(ctx, id, ReasonSignOut, entry(e, at, FullRef(principalID, id))); err != nil {
		return fmt.Errorf("end session: %w", err)
	}

	return nil
}

// Begin names a new sign-in request: its state, the secret that the
// authorization request and the binding cookie carry (NewSecret makes
// one), the provider, the nonce and the PKCE verifier of the authorization
// request, the return path, and the max_age of the authorization request
// when HasMaxAge is true. Method is the kind of the sign-in method: a request of
// MethodOIDC and of MethodOAuth has a nonce and a verifier, and one of MethodCAS
// has neither. No other method starts a request.
type Begin struct {
	State      Secret
	Method     MethodKind
	Provider   string
	Nonce      string
	Verifier   string
	ReturnPath string
	MaxAge     time.Duration
	HasMaxAge  bool
}

// proofFits reports whether in has exactly the nonce and the PKCE verifier that
// its method needs. A plain OAuth 2.0 request sends no nonce, but it keeps a
// random one, because the store refuses a verifier with no nonce.
func (in Begin) proofFits() bool {
	if in.Method == MethodCAS {
		return in.Nonce == "" && in.Verifier == ""
	}

	hasClient := in.Method == MethodOIDC || in.Method == MethodOAuth

	return hasClient && in.Nonce != "" && in.Verifier != ""
}

// NewRequest returns the claims of the sign-in request cookie of in: the
// request, which expires after RequestLifetime, and the digest of its state.
// It returns ErrInvalid when in fails validation.
func (s *Sessions) NewRequest(in Begin) (RequestClaims, error) {
	if !in.proofFits() {
		return RequestClaims{}, fmt.Errorf(
			"begin sign-in: %w: the nonce and the verifier do not fit the method %q",
			ErrInvalid,
			in.Method,
		)
	}
	at := s.Now()
	r := Request{
		CreatedAt:  at,
		ExpiresAt:  at.Add(RequestLifetime),
		Provider:   in.Provider,
		Nonce:      in.Nonce,
		Verifier:   in.Verifier,
		ReturnPath: in.ReturnPath,
		MaxAge:     in.MaxAge,
		HasMaxAge:  in.HasMaxAge,
	}

	if err := r.Validate(); err != nil {
		return RequestClaims{}, fmt.Errorf("begin sign-in: %w", err)
	}

	return RequestClaims{Request: r, StateDigest: DigestOf(in.State), RefreshKey: Thumbprint{}}, nil
}

// MatchRequest returns the request of the opened cookie c for a callback of
// the provider with the state of its query. It returns ErrNotFound when the
// digest of state is not the one of c, when c is of another provider, when
// it expired, or when its request is not one that NewRequest makes.
func (s *Sessions) MatchRequest(c RequestClaims, state Secret, provider string) (Request, error) {
	digest, now, r := DigestOf(state), s.Now(), c.Request

	if subtle.ConstantTimeCompare(digest[:], c.StateDigest[:]) != 1 || r.Provider != provider {
		return Request{}, fmt.Errorf("%w: the sign-in request is not the one of the callback", ErrNotFound)
	}

	// Defense in depth: the open of the cookie refuses an expired one too, and
	// the start validates each request before the seal. These checks stay so
	// that a sealer that omits them, or a cookie that other code sealed, gives
	// no long life and no return path to another host.
	if now.Before(r.CreatedAt) || !now.Before(r.ExpiresAt) ||
		r.ExpiresAt.Sub(r.CreatedAt) > RequestLifetime || r.Validate() != nil {
		return Request{}, fmt.Errorf("%w: the sign-in request expired or is not valid", ErrNotFound)
	}

	return r, nil
}

// entry completes the entry of the caller for one change of the record
// object at the time at.
func entry(e audit.Entry, at time.Time, object string) audit.Entry {
	e.At = at
	e.Namespace = audit.ServerScope
	e.Kind = audit.KindChange
	e.Outcome = audit.OutcomeSuccess
	e.Object = object

	return e
}

// create stores sess, through the provider session store when in.Stored is non-nil.
func (s *Sessions) create(ctx context.Context, in Start, sess Session, d Digest, e audit.Entry) (Session, error) {
	if in.Alert != nil {
		return s.createWithAlert(ctx, in, sess, d, e)
	}

	if in.Stored == nil {
		return s.store.CreateSession(ctx, sess, d, e)
	}

	if s.providers == nil {
		return Session{}, fmt.Errorf("%w: provider session store", ErrMissingDependency)
	}

	return s.providers.CreateProviderSession(ctx, sess, in.Stored, d, e)
}

// createWithAlert stores sess and the alert of the Start together. It
// fails closed: a store that cannot write an alert, or a Start with a stored
// provider, stores no session.
func (s *Sessions) createWithAlert(
	ctx context.Context, in Start, sess Session, d Digest, e audit.Entry,
) (Session, error) {
	alerts, ok := s.store.(AlertStore)
	if !ok || in.Stored != nil {
		return Session{}, fmt.Errorf(
			"%w: a store that writes a session and an alert in one transaction", ErrMissingDependency,
		)
	}

	n := *in.Alert
	n.ObjectID = sess.ID
	n.DedupeKey = string(n.Type) + "/" + sess.ID

	// Copy the map: the caller keeps its own notification.
	n.Attributes = maps.Clone(n.Attributes)
	if n.Attributes == nil {
		n.Attributes = map[string]string{}
	}

	n.Attributes["session"] = sess.ID
	n.Attributes["principal"] = sess.PrincipalID

	return alerts.CreateSessionWithAlert(ctx, sess, d, e, n.Fit())
}

// touch records a use of sess at now. A use inside TouchEvery of the last
// one writes nothing, so a console request sends no write to the database
// in the common case. The store applies the same bound, so a race between
// two instances writes at most one use. In maintenance mode the store refuses
// the write, and touch skips the use instead of failing the request.
func (s *Sessions) touch(ctx context.Context, sess Session, now time.Time, l Limits) error {
	if !sess.LastSeenAt.IsZero() && now.Sub(sess.LastSeenAt) < TouchEvery {
		return nil
	}

	err := s.store.TouchSession(ctx, sess.ID, now, TouchEvery, l)
	if errors.Is(err, maintenance.ErrInMaintenance) {
		// Maintenance mode refuses the write of a use. The session stays valid
		// and the console keeps reading, for example the progress of a restore.
		return nil
	}

	if err != nil {
		return fmt.Errorf("record session use: %w", err)
	}

	return nil
}

// admission decides whether the request e of the session m may go on at now.
type admission func(ctx context.Context, m *Match, e *audit.Entry, now time.Time) error

// admitSignOut is the admission of a request that ends the session: it goes on
// with no entry, because the end of the session writes its own.
func admitSignOut(context.Context, *Match, *audit.Entry, time.Time) error { return nil }

// admitAgain is the admission of the second check of a request: a break-glass
// session needs its valid reason still, and gets no entry.
func admitAgain(_ context.Context, m *Match, _ *audit.Entry, _ time.Time) error {
	if _, ok := m.Session.BreakGlassReason(); m.Owner.BreakGlass && !ok {
		return fmt.Errorf("%w: %w", ErrUnauthenticated, ErrNoSignInReason)
	}

	return nil
}

// resolve reads the session of secret and checks that it can authenticate the
// request e. A nil e writes no entry of a refusal. admit runs after the checks and before the write of the use.
func (s *Sessions) resolve(ctx context.Context, secret Secret, e *audit.Entry, admit admission) (Match, error) {
	m, err := s.store.GetSessionByDigest(ctx, DigestOf(secret))
	if errors.Is(err, ErrNotFound) {
		return Match{}, ErrUnauthenticated
	}

	if err != nil {
		return Match{}, fmt.Errorf("read session: %w", err)
	}

	now := s.Now()
	limits, err := s.limitsFor(ctx, &m.Owner, m.Policy.Limits)
	if err != nil {
		return Match{}, fmt.Errorf("%w: %w", ErrUnauthenticated, err)
	}

	if cause, refused := s.refusalOf(&m, now, limits); refused != nil {
		s.refuseRequest(ctx, &m, e, now, cause)

		return Match{}, refused
	}

	// The entry comes before the write of the use, so a request with no entry
	// changes nothing.
	if err := admit(ctx, &m, e, now); err != nil {
		return Match{}, err
	}

	if err := s.touch(ctx, m.Session, now, limits); err != nil {
		return Match{}, err
	}

	return m, nil
}
