package mfasvc

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/directoryconf"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// Audit actions of the second factor of a sign-in.
const (
	// ActionSecondFactorAsked is a correct password that gave a pending sign-in
	// and no session.
	ActionSecondFactorAsked = "sign-in.second-factor-asked"
	// ActionSecondFactorRefused is a second factor that gave no session.
	ActionSecondFactorRefused = "sign-in.second-factor-refused"
	// ActionRecoveryCodeUsed is the use of a recovery code.
	ActionRecoveryCodeUsed = "recovery-code.used"
)

// ErrSecondFactorFailed reports a second factor that gives no session. It does
// not tell the reason: the audit entry does.
var ErrSecondFactorFailed = errors.New("the second factor is not valid")

// SecondFactor names the kind of a second factor.
type SecondFactor string

// The second factors.
const (
	SecondFactorTOTP         SecondFactor = "totp"
	SecondFactorRecoveryCode SecondFactor = "recovery-code"
	SecondFactorPasskey      SecondFactor = "passkey"
)

// FactorAnswer is the second factor that a person gives.
type FactorAnswer struct {
	Method SecondFactor
	// Code is the TOTP code or the recovery code.
	Code string
	// Response is the response of the authenticator of a passkey.
	Response []byte
}

// TOTPCodes checks a TOTP code against a sealed factor.
type TOTPCodes interface {
	// Match reports whether code is valid at the time at, and its time step.
	Match(ctx context.Context, f *stepup.TOTP, code string, at time.Time) (int64, bool, error)
}

// Assertions runs the passkey ceremony of a second factor. *Service meets it.
type Assertions interface {
	BeginAssertion(ctx context.Context, a Actor, k mfa.Ceremony, b Binding) ([]byte, error)
	FinishAssertion(ctx context.Context, a Actor, k mfa.Ceremony, b Binding, response []byte) (mfa.Passkey, error)
}

// PersonStates reads the state of a person.
type PersonStates interface {
	PrincipalState(ctx context.Context, id string) (session.PrincipalState, error)
}

// SessionStarter starts a session. *session.Sessions meets it.
type SessionStarter interface {
	Start(ctx context.Context, e audit.Entry, in session.Start) (session.Session, session.Secret, error)
	Now() time.Time
}

// GateStore is the part of the store that the gate uses.
type GateStore interface {
	mfa.RecoveryCodeStore
	// Passkeys returns the passkeys of the person personID.
	Passkeys(ctx context.Context, personID string) ([]mfa.Passkey, error)
}

// FactorLocks counts the wrong second factors of a person. Every
// authgate.NameLockCounter meets it.
type FactorLocks interface {
	AddNameFailure(ctx context.Context, f authgate.NameFailure) (authgate.NameLock, error)
	ClearNameFailures(ctx context.Context, scope, name, sub string) error
	NameLocks(ctx context.Context, scope, name string) ([]authgate.NameLock, error)
}

// GateConfig holds the dependencies of a Gate. Assertions may be nil: the gate
// then refuses a passkey. Log may be nil. Every other field is required.
type GateConfig struct {
	Policy     mfa.PolicySource
	Store      GateStore
	TOTP       stepup.TOTPStore
	Codes      TOTPCodes
	Assertions Assertions
	States     PersonStates
	Sessions   SessionStarter
	Sealer     session.StateSealer
	Audit      Auditor
	// Locks holds the count of wrong second factors of each person, which every
	// pending sign-in and every kind of factor share.
	Locks FactorLocks
	Log   *slog.Logger
}

// Gate stands between a correct password and a session. It turns the password
// into a pending sign-in when the person needs a second factor, and it turns
// the pending sign-in into a session after a valid factor.
//
// The pending sign-in is only a sealed cookie: the server stores nothing for
// it. So the limit on guesses is the lock of the factors of the person, which
// a new pending sign-in or a copy of the cookie does not reset.
type Gate struct {
	cfg GateConfig
}

// NewGate returns a Gate. It returns ErrMissingDependency for a required
// dependency that is nil.
func NewGate(cfg GateConfig) (*Gate, error) {
	for name, missing := range map[string]bool{
		"policy": cfg.Policy == nil, "store": cfg.Store == nil, "TOTP store": cfg.TOTP == nil,
		"TOTP codes": cfg.Codes == nil, "person states": cfg.States == nil, "sessions": cfg.Sessions == nil,
		"sealer": cfg.Sealer == nil, "audit": cfg.Audit == nil, "locks": cfg.Locks == nil,
	} {
		if missing {
			return nil, fmt.Errorf("%w: %s", ErrMissingDependency, name)
		}
	}

	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}

	return &Gate{cfg: cfg}, nil
}

// FirstFactor is a password that the server accepted.
type FirstFactor struct {
	AuthTime time.Time
	PersonID string
	// Provider is the sign-in provider that the session will name.
	Provider string
	// Stored is the provider used for the directory password, or nil for a
	// local password or a provider of the configuration.
	Stored *session.ProviderConfig
	// Generation is the session generation that the read of the password
	// returned.
	Generation uint64
	// Counts are the failure counts of the password. The gate clears them after
	// the session is stored: only the end of the full sign-in clears a count.
	Counts            []authgate.PasswordCount
	SSOProviderExists bool
	LocalPasswordSet  bool
}

// PendingSignIn is the answer of Begin. Needed is false when the password
// alone gives the session.
type PendingSignIn struct {
	ExpiresAt time.Time
	// Cookie is the sealed value of the pending cookie. It is a secret.
	Cookie string
	Needed bool
}

// Begin decides whether the password f needs a second factor, and makes the
// pending sign-in when it does. An error means no session: a policy or a
// factor that cannot be read refuses the sign-in and writes an audit entry.
func (g *Gate) Begin(ctx context.Context, base audit.Entry, f *FirstFactor) (PendingSignIn, error) {
	var none PendingSignIn

	policy, err := g.cfg.Policy.Policy(ctx)
	if err != nil {
		return none, g.unavailable(ctx, base, f.PersonID, "the MFA policy cannot be read", err)
	}

	if !policy.Enabled {
		return none, nil
	}

	has, err := g.HasFactor(ctx, f.PersonID)
	if err != nil {
		return none, g.unavailable(ctx, base, f.PersonID, "the factors cannot be read", err)
	}

	if !NeedsSecondFactor(policy, SignInFacts{
		HasFactor: has, SSOProviderExists: f.SSOProviderExists, LocalPasswordSet: f.LocalPasswordSet,
	}) {
		return none, nil
	}

	at := g.cfg.Sessions.Now()
	expires := at.Add(mfa.PendingLifetime)

	claims := session.PendingClaims{
		CreatedAt: at, ExpiresAt: expires, AuthTime: f.AuthTime, PrincipalID: f.PersonID, Provider: f.Provider,
		Restriction: session.RestrictionNone, Generation: f.Generation, RefreshKey: session.Thumbprint{},
		Counts: wireCounts(f.Counts), DirectoryURL: "", DirectorySubject: "", DirectoryVersion: 0,
	}
	if f.Stored != nil {
		// The caller already checked this provider. Check the ID again before
		// sealing so a check of another directory cannot reach the session write.
		if f.Stored.ID != f.Provider || f.Stored.Mode != session.ModeLDAP || !f.Stored.CanSignIn() {
			return none, g.refuse(ctx, base, f.PersonID, "the directory of the password is not valid")
		}

		binding := f.Stored.Binding()
		claims.DirectoryURL, claims.DirectorySubject = binding.DirectoryURL, binding.DirectorySubject
		claims.DirectoryVersion = f.Stored.Version
	}

	cookie, err := g.cfg.Sealer.SealPending(ctx, claims)
	if err != nil {
		return none, g.unavailable(ctx, base, f.PersonID, "the pending cookie cannot be sealed", err)
	}

	// The person sees who has the password: a correct password with no second
	// factor after it leaves this entry.
	asked := g.entry(base, f.PersonID, ActionSecondFactorAsked, audit.OutcomeSuccess, "correct password")
	asked.Changes = append(asked.Changes, base.Changes...)

	if _, err := g.cfg.Audit.AppendServer(ctx, asked); err != nil {
		return none, fmt.Errorf("%w: append the entry of the pending sign-in: %w", mfa.ErrUnavailable, err)
	}

	return PendingSignIn{ExpiresAt: expires, Cookie: cookie, Needed: true}, nil
}

// pendingIDBytes is how many bytes of the digest of the cookie name a pending
// sign-in.
const pendingIDBytes = 16

// openPending is a pending sign-in that passed the seal.
type openPending struct {
	claims session.PendingClaims
	// id names the pending sign-in in the challenge of a passkey. It comes from
	// the digest of the cookie, so a challenge works for one cookie only.
	id string
}

// PasskeyOptions starts the passkey ceremony of the pending sign-in of cookie
// and returns the JSON of the request options.
//
// The start writes a row, so it uses one unit of a budget with spend. It does so
// only after the checks of the pending sign-in, so a caller with no correct
// password cannot use the budget. An error of spend refuses the start, and the
// error then wraps ErrNotRecorded and the error of spend.
func (g *Gate) PasskeyOptions(
	ctx context.Context, base audit.Entry, cookie string, spend func(context.Context) error,
) ([]byte, error) {
	binding, err := g.bindPendingPasskey(ctx, base, cookie)
	if err != nil {
		return nil, err
	}

	// Defense in depth: the route always gives a budget. This check stays so that
	// a new caller cannot start ceremonies with no limit.
	if spend == nil {
		return nil, g.refuse(ctx, base, binding.PersonID, "the start has no budget")
	}

	if err = spend(ctx); err != nil {
		return nil, fmt.Errorf("%w: budget of the starts: %w", ErrNotRecorded, err)
	}

	options, err := g.cfg.Assertions.BeginAssertion(ctx, passkeyActor(base), mfa.CeremonySecondFactor, binding)
	if err != nil {
		// BeginAssertion wrote the entry of the refusal.
		return nil, factorError(err)
	}

	return options, nil
}

// PasskeyBinding checks the current authority of a pending sign-in before
// looking up a keyed answer. The cookie itself never enters the replay store.
func (g *Gate) PasskeyBinding(ctx context.Context, base audit.Entry, cookie string) (Binding, error) {
	binding, err := g.bindPendingPasskey(ctx, base, cookie)
	if err != nil {
		return Binding{}, err
	}

	// A replay skips BeginAssertion. Check that the person still has a
	// usable passkey before disclosing even the ID of an earlier challenge.
	keys, err := g.cfg.Store.Passkeys(ctx, binding.PersonID)
	if err != nil {
		return Binding{}, g.unavailable(ctx, base, binding.PersonID, "the passkeys cannot be read", err)
	}

	for i := range keys {
		if keys[i].SuspendedAt.IsZero() {
			return binding, nil
		}
	}

	return Binding{}, g.refuse(ctx, base, binding.PersonID, "no passkey to assert")
}

// SecondFactorSignIn is a session after a valid second factor.
type SecondFactorSignIn struct {
	Session session.Session
	Secret  session.Secret
	Method  mfa.FirstMethod
	// Factor is the second factor that the person gave.
	Factor SecondFactor
}

// Finish checks the second factor of the pending sign-in of cookie and gives
// the session. It counts the attempt on the person before it checks the
// factor, so that parallel guesses never get more checks than the limit. Only
// a session clears the count. It returns
// ErrSecondFactorFailed for a refusal, after the audit entry.
func (g *Gate) Finish(
	ctx context.Context, base audit.Entry, cookie string, answer *FactorAnswer,
) (SecondFactorSignIn, error) {
	var none SecondFactorSignIn

	o, err := g.open(ctx, base, cookie)
	if err != nil {
		return none, err
	}

	owner, err := g.person(ctx, base, &o)
	if err != nil {
		return none, err
	}

	if err := g.count(ctx, base, o.claims.PrincipalID); err != nil {
		return none, err
	}

	if err := g.check(ctx, base, &o, answer); err != nil {
		return none, err
	}

	return g.complete(ctx, base, &o, owner, answer.Method)
}

// HasFactor reports whether the person has a passkey or an active TOTP factor.
// A suspended passkey and a disabled TOTP factor count: a factor that stops
// working must never make a password enough.
func (g *Gate) HasFactor(ctx context.Context, personID string) (bool, error) {
	keys, err := g.cfg.Store.Passkeys(ctx, personID)
	if err != nil {
		return false, fmt.Errorf("read the passkeys: %w", err)
	}

	if len(keys) > 0 {
		return true, nil
	}

	_, err = g.cfg.TOTP.TOTP(ctx, personID)

	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, stepup.ErrNotFound):
		return false, nil
	default:
		return false, fmt.Errorf("read the TOTP factor: %w", err)
	}
}

// PendingBinding checks the seal, person, generation and factor lock before
// looking up a keyed answer. A replay neither counts another attempt nor
// asks the person to spend a one-use factor again.
func (g *Gate) PendingBinding(ctx context.Context, base audit.Entry, cookie string) (Binding, error) {
	o, err := g.open(ctx, base, cookie)
	if err != nil {
		return Binding{}, err
	}

	if _, err = g.person(ctx, base, &o); err != nil {
		return Binding{}, err
	}

	if lockErr := g.checkLock(ctx, base, o.claims.PrincipalID); lockErr != nil {
		return Binding{}, lockErr
	}

	return bindingOf(&o), nil
}

func (g *Gate) bindPendingPasskey(ctx context.Context, base audit.Entry, cookie string) (Binding, error) {
	binding, err := g.PendingBinding(ctx, base, cookie)
	if err != nil {
		return Binding{}, err
	}

	if g.cfg.Assertions == nil {
		return Binding{}, g.refuse(ctx, base, binding.PersonID, "the server has no passkeys")
	}

	return binding, nil
}

// open returns the pending sign-in of cookie. The seal proves the person, the
// provider, the generation and the times. When the keys cannot be read, nothing
// is known about the cookie: the error then wraps ErrNotRecorded and
// mfa.ErrUnavailable, because a caller can cause it without end.
func (g *Gate) open(ctx context.Context, base audit.Entry, cookie string) (openPending, error) {
	var none openPending

	// A client that goes away cannot turn a bad cookie into an outage, which
	// uses no unit of the budget of its address.
	read, cancel := context.WithTimeout(context.WithoutCancel(ctx), denyTimeout)
	defer cancel()

	claims, err := g.cfg.Sealer.OpenPending(read, cookie, g.cfg.Sessions.Now())

	switch {
	case err == nil:
	case errors.Is(err, session.ErrCookieExpired), errors.Is(err, session.ErrCookieMalformed),
		errors.Is(err, session.ErrCookieKeyUnknown), errors.Is(err, session.ErrCookieOpen):
		return none, g.refuse(ctx, base, "", "no valid pending cookie")
	default:
		return none, fmt.Errorf("%w: %w: open the pending cookie: %w", ErrNotRecorded, mfa.ErrUnavailable, err)
	}

	// Defense in depth: Begin writes these claims. This check stays so that a
	// sign-in that can only enroll a factor never gets a full session here, and
	// it does not rely on the seal.
	if claims.PrincipalID == "" || claims.Restriction != session.RestrictionNone || claims.Generation == 0 {
		return none, g.refuse(ctx, base, claims.PrincipalID, "the pending cookie gives no full session")
	}

	d := mfa.DigestOf([]byte(cookie))

	return openPending{claims: claims, id: mfa.PendingIDPrefix + hex.EncodeToString(d[:pendingIDBytes])}, nil
}

// checkLock refuses while the lock of the factors of the person holds. It
// counts nothing.
func (g *Gate) checkLock(ctx context.Context, base audit.Entry, person string) error {
	locks, err := g.cfg.Locks.NameLocks(ctx, authgate.ScopeFactor, person)
	if err != nil {
		return g.unavailable(ctx, base, person, "the lock of the factors cannot be read", err)
	}

	now := g.cfg.Sessions.Now()

	for _, l := range locks {
		if l.LockedUntil.After(now) {
			return g.refuse(ctx, base, person, "the factors of the person are locked")
		}
	}

	return nil
}

// count adds the attempt to the count of the person, before the check of the
// factor. The attempt that reaches the limit passes and sets the lock.
func (g *Gate) count(ctx context.Context, base audit.Entry, person string) error {
	_, err := g.cfg.Locks.AddNameFailure(ctx, authgate.NameFailure{
		Events: g.lockEvents(base, person), Scope: authgate.ScopeFactor, Name: person, Sub: "",
		Rule: authgate.FactorRule(),
	})

	switch {
	case err == nil:
		return nil
	case errors.Is(err, authgate.ErrNameLocked):
		return g.refuse(ctx, base, person, "the factors of the person are locked")
	default:
		return g.unavailable(ctx, base, person, "the attempt cannot be counted", err)
	}
}

// lockEvents returns the records of a lock: the entries, and the alert to the
// administrators and to the person. The person needs it, because each attempt
// comes after a correct password. The server cannot deliver a notification to
// one person yet, so the administrators get it.
func (g *Gate) lockEvents(base audit.Entry, person string) *authgate.LockEvents {
	const cause = "wrong second factors after a correct password"

	return &authgate.LockEvents{
		Locked: g.entry(base, person, authgate.ActionNameLocked, audit.OutcomeDenied, cause),
		Ended:  g.entry(base, person, authgate.ActionNameLockEnded, audit.OutcomeSuccess, cause),
		Alert: notify.Notification{
			ID: ident.NewID(notify.IDPrefix), Type: notify.SignInLocked, Scope: notify.ServerScope(),
			Object: notify.NotificationsObject(notify.ServerScope()), ObjectID: "", Subject: history.ServerSubject,
			Agent: "", Severity: notify.SeverityWarning, Summary: "", Links: nil, Attributes: nil,
			Recipients: []notify.Recipient{
				{Principal: person, Group: "", Admins: false}, {Principal: "", Group: "", Admins: true},
			},
			DedupeKey: "", At: g.cfg.Sessions.Now(), Sequence: 0,
		},
	}
}

// person returns the owner of the pending sign-in when the person can still
// sign in: the state did not change since the password.
func (g *Gate) person(ctx context.Context, base audit.Entry, o *openPending) (session.Owner, error) {
	var none session.Owner

	id := o.claims.PrincipalID

	st, err := g.cfg.States.PrincipalState(ctx, id)

	switch {
	case errors.Is(err, session.ErrPrincipalNotFound):
		return none, g.refuse(ctx, base, id, "no principal")
	case err != nil:
		return none, g.unavailable(ctx, base, id, "the person cannot be read", err)
	case st.Owner.ID != id || st.Owner.Kind != principal.KindPerson || st.Owner.BreakGlass:
		return none, g.refuse(ctx, base, id, "the principal cannot sign in with a password")
	case !st.Owner.DisabledAt.IsZero():
		return none, g.refuse(ctx, base, id, "the principal is disabled")
	case st.Generation != o.claims.Generation:
		// A reset, a password change or a disable after the password ends the
		// pending sign-in. Defense in depth: the store compares the generation
		// of the session too. This check does not rely on it, and it runs
		// before a recovery code is spent.
		return none, g.refuse(ctx, base, id, "the session generation changed after the password")
	}

	return st.Owner, nil
}

// check checks the factor. A refusal has its audit entry.
func (g *Gate) check(ctx context.Context, base audit.Entry, o *openPending, answer *FactorAnswer) error {
	switch answer.Method {
	case SecondFactorTOTP:
		return g.checkTOTP(ctx, base, o.claims.PrincipalID, answer.Code)
	case SecondFactorRecoveryCode:
		return g.checkRecoveryCode(ctx, base, o.claims.PrincipalID, answer.Code)
	case SecondFactorPasskey:
		if g.cfg.Assertions == nil {
			return g.refuse(ctx, base, o.claims.PrincipalID, "the server has no passkeys")
		}

		// FinishAssertion writes the entry of a refusal.
		_, err := g.cfg.Assertions.FinishAssertion(
			ctx, passkeyActor(base), mfa.CeremonySecondFactor, bindingOf(o), answer.Response,
		)

		return factorError(err)
	default:
		return g.refuse(ctx, base, o.claims.PrincipalID, "unknown method")
	}
}

// checkTOTP compares the code and accepts its time step once.
func (g *Gate) checkTOTP(ctx context.Context, base audit.Entry, person, code string) error {
	f, err := g.cfg.TOTP.TOTP(ctx, person)

	switch {
	case errors.Is(err, stepup.ErrNotFound):
		return g.refuse(ctx, base, person, "no TOTP factor")
	case err != nil:
		return g.unavailable(ctx, base, person, "the TOTP factor cannot be read", err)
	}

	at := g.cfg.Sessions.Now()

	step, ok, err := g.cfg.Codes.Match(ctx, &f, code, at)

	switch {
	case err != nil:
		return g.unavailable(ctx, base, person, "the TOTP code cannot be checked", err)
	case !ok:
		return g.refuse(ctx, base, person, "wrong TOTP code")
	}

	err = g.cfg.TOTP.AcceptSignInStep(ctx, stepup.TOTPRef{PersonID: person, ID: f.ID}, step, at,
		g.entry(base, person, ActionSecondFactorRefused, audit.OutcomeDenied, "TOTP step used, locked or disabled"))

	switch {
	case err == nil:
		return nil
	case errors.Is(err, stepup.ErrUsed), errors.Is(err, stepup.ErrLocked), errors.Is(err, stepup.ErrDisabled),
		errors.Is(err, stepup.ErrNotFound):
		// The store wrote the entry of the refusal in its transaction.
		return ErrSecondFactorFailed
	default:
		return g.unavailable(ctx, base, person, "the TOTP step cannot be accepted", err)
	}
}

// checkRecoveryCode spends a recovery code of the person.
func (g *Gate) checkRecoveryCode(ctx context.Context, base audit.Entry, person, code string) error {
	if code == "" || len(code) > maxRecoveryCode || strings.ContainsFunc(code, ident.IsHiddenRune) {
		return g.refuse(ctx, base, person, "recovery code not valid")
	}

	_, err := g.cfg.Store.UseRecoveryCode(ctx, person, mfa.DigestOf([]byte(code)),
		g.entry(base, person, ActionRecoveryCodeUsed, audit.OutcomeSuccess, "second factor of a sign-in"),
		g.entry(base, person, ActionSecondFactorRefused, audit.OutcomeDenied, "wrong recovery code"))

	switch {
	case err == nil:
		return nil
	case errors.Is(err, mfa.ErrNotFound), errors.Is(err, mfa.ErrInvalid):
		// The store wrote the entry of the refusal in its transaction.
		return ErrSecondFactorFailed
	default:
		return g.unavailable(ctx, base, person, "the recovery code cannot be checked", err)
	}
}

// maxRecoveryCode is the most bytes of a recovery code that the gate reads.
const maxRecoveryCode = 64

// complete starts the session, and then clears the count of the person.
func (g *Gate) complete(
	ctx context.Context, base audit.Entry, o *openPending, owner session.Owner, factor SecondFactor,
) (SecondFactorSignIn, error) {
	var none SecondFactorSignIn

	person, method := o.claims.PrincipalID, methodOf(o.claims.Provider)

	e := base
	e.Subject = owner.Subject
	e.Action = session.ActionSignIn
	e.Changes = []audit.Change{
		{Key: "method", Old: nil, New: string(method), Layer: "", TakesEffect: ""},
		{Key: "secondFactor", Old: nil, New: string(factor), Layer: "", TakesEffect: ""},
	}

	used, valid := pendingProvider(&o.claims)
	if !valid {
		return none, g.refuse(ctx, base, person, "the pending directory is not valid")
	}

	sess, secret, err := g.cfg.Sessions.Start(ctx, e, session.Start{
		AuthTime: o.claims.AuthTime, PrincipalID: person, Provider: o.claims.Provider, SourceIP: base.SourceIP,
		UserAgent: base.UserAgent, Generation: o.claims.Generation, Stored: used, Reason: "", Alert: nil,
	})

	switch {
	case errors.Is(err, session.ErrGenerationChanged), errors.Is(err, session.ErrPrincipalDisabled),
		errors.Is(err, session.ErrPrincipalNotFound):
		return none, g.refuse(ctx, base, person, "the person changed after the password")
	case errors.Is(err, session.ErrProviderChanged), errors.Is(err, session.ErrProviderDisabled),
		errors.Is(err, session.ErrProviderNotFound), errors.Is(err, session.ErrBindingLost), errors.Is(err, session.ErrIssuerChanged):
		return none, g.refuse(ctx, base, person, "the directory changed after the password")
	case err != nil:
		return none, g.unavailable(ctx, base, person, "the session cannot be stored", err)
	}

	g.clearCounts(ctx, person, countsOfWire(o.claims.Counts))

	return SecondFactorSignIn{Session: sess, Secret: secret, Method: method, Factor: factor}, nil
}

// pendingProvider reconstructs only the fields that the session store
// compares in the transaction of the write. A second read of the current
// provider here would lose the version and binding of the first factor.
// The second result reports whether the claims are consistent. A local
// or static password has no stored provider and returns nil, true.
func pendingProvider(c *session.PendingClaims) (*session.ProviderConfig, bool) {
	if c.DirectoryVersion == 0 && c.DirectoryURL == "" && c.DirectorySubject == "" {
		return nil, true
	}

	// A bad cookie must not omit a field of the comparison, even if the
	// check at the first factor failed to refuse it.
	if c.Provider == session.LocalProviderID || !session.ValidProviderID(c.Provider) ||
		c.DirectoryVersion < 1 || c.DirectoryURL == "" || !session.ValidDirectorySubject(c.DirectorySubject) {
		return nil, false
	}

	var settings directoryconf.Settings
	settings.URL, settings.Subject = c.DirectoryURL, c.DirectorySubject

	var p session.ProviderConfig
	p.ID, p.Mode, p.Version = c.Provider, session.ModeLDAP, c.DirectoryVersion
	doc, err := settings.Document()
	if err != nil {
		return nil, false
	}

	p.Directory = doc
	return &p, true
}

// methodOf returns the first method of a sign-in of the provider. A password
// of a directory is the only other password that the gate gets.
func methodOf(provider string) mfa.FirstMethod {
	if provider == session.LocalProviderID {
		return mfa.FirstPassword
	}

	return mfa.FirstLDAP
}

// wireCounts returns the wire form of the counts of a pending sign-in.
func wireCounts(counts []authgate.PasswordCount) [][2]string {
	if len(counts) == 0 {
		return nil
	}

	out := make([][2]string, 0, len(counts))
	for _, c := range counts {
		out = append(out, [2]string{c.Name, c.Source})
	}

	return out
}

// countsOfWire is the inverse of wireCounts.
func countsOfWire(counts [][2]string) []authgate.PasswordCount {
	if len(counts) == 0 {
		return nil
	}

	out := make([]authgate.PasswordCount, 0, len(counts))
	for _, c := range counts {
		out = append(out, authgate.PasswordCount{Name: c[0], Source: c[1]})
	}

	return out
}

// clearCounts clears the count of the second factors of the person and the
// failure counts of the password, after the session is stored. A failed clear
// leaves the count, which is the safe direction, so the sign-in still
// succeeds.
func (g *Gate) clearCounts(ctx context.Context, person string, counts []authgate.PasswordCount) {
	type key struct{ scope, name, sub string }

	keys := []key{{authgate.ScopeFactor, person, ""}}

	for _, c := range counts {
		if c.Name != "" {
			keys = append(keys,
				key{authgate.ScopePassword, c.Name, c.Source}, key{authgate.ScopePasswordName, c.Name, ""})
		}
	}

	for _, k := range keys {
		if err := g.cfg.Locks.ClearNameFailures(ctx, k.scope, k.name, k.sub); err != nil {
			g.cfg.Log.WarnContext(ctx, "a count of a sign-in was not cleared",
				slog.String("scope", k.scope), slog.String("error", err.Error()))
		}
	}
}

// entry returns the entry of action about the person, with the cause.
func (g *Gate) entry(base audit.Entry, person, action string, outcome audit.Outcome, cause string) audit.Entry {
	e := base
	e.At = g.cfg.Sessions.Now()
	e.Namespace = audit.ServerScope
	e.Kind = audit.KindSecurity
	e.Outcome = outcome
	e.Action = action
	e.Object = unknownPerson
	e.Changes = []audit.Change{{Key: causeKey, Old: nil, New: cause, Layer: "", TakesEffect: ""}}

	if person != "" {
		e.Object = principal.Ref(person)
	}

	return e
}

// unknownPerson is the audit object of a second factor with no pending cookie.
const unknownPerson = "principal:unknown"

// refuse writes the entry of a refusal and returns ErrSecondFactorFailed.
func (g *Gate) refuse(ctx context.Context, base audit.Entry, person, cause string) error {
	e := g.entry(base, person, ActionSecondFactorRefused, audit.OutcomeDenied, cause)

	return g.deny(ctx, e, ErrSecondFactorFailed)
}

// unavailable writes the entry of a step that could not run and returns an
// error that wraps mfa.ErrUnavailable. The sign-in gets no session.
func (g *Gate) unavailable(ctx context.Context, base audit.Entry, person, cause string, err error) error {
	return g.deny(ctx, g.entry(base, person, ActionSecondFactorRefused, audit.OutcomeFailure, cause),
		fmt.Errorf("%w: %s: %w", mfa.ErrUnavailable, cause, err))
}

// deny appends e and returns err. A client that closes its connection cannot
// stop the append.
func (g *Gate) deny(ctx context.Context, e audit.Entry, err error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), denyTimeout)
	defer cancel()

	if _, appendErr := g.cfg.Audit.AppendServer(ctx, e); appendErr != nil {
		g.cfg.Log.ErrorContext(ctx, "append the audit entry of a second factor refusal",
			slog.String("error", appendErr.Error()))

		return errors.Join(err, fmt.Errorf("append the audit entry of a refusal: %w", appendErr))
	}

	return err
}

// factorError maps an error of the passkey service, which wrote the entry.
func factorError(err error) error {
	if err == nil || errors.Is(err, mfa.ErrUnavailable) {
		return err
	}

	return errors.Join(ErrSecondFactorFailed, err)
}

func bindingOf(o *openPending) Binding {
	return Binding{PersonID: o.claims.PrincipalID, PendingID: o.id}
}

func passkeyActor(base audit.Entry) Actor {
	return Actor{Entry: base, PrincipalID: "", SessionID: "", Caller: nil, SignedInAt: time.Time{}, Fresh: false}
}
