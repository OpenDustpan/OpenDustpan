package mfasvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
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
	// ActionSecondFactorCounted is the count of one attempt, which the server
	// writes before it checks the factor.
	ActionSecondFactorCounted = "sign-in.second-factor-counted"
	// ActionSecondFactorLocked is the sign-in lock of a TOTP factor.
	ActionSecondFactorLocked = "sign-in.second-factor-locked"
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

// SessionDrafts makes a session that the caller stores. *session.Sessions
// meets it.
type SessionDrafts interface {
	Draft(e *audit.Entry, in *session.Start) (session.Session, session.Secret, error)
	Now() time.Time
}

// GateStore is the part of the store that the gate uses.
type GateStore interface {
	mfa.PendingStore
	mfa.RecoveryCodeStore
	// Passkeys returns the passkeys of the person personID.
	Passkeys(ctx context.Context, personID string) ([]mfa.Passkey, error)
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
	Sessions   SessionDrafts
	Sealer     session.StateSealer
	Audit      Auditor
	// Locks clears the failure counts of the password. Nil leaves them, which is
	// the safe direction.
	Locks CountClearer
	Log   *slog.Logger
}

// CountClearer clears the failure counts of a password sign-in.
type CountClearer interface {
	ClearNameFailures(ctx context.Context, scope, name, sub string) error
}

// Gate stands between a correct password and a session. It turns the password
// into a pending sign-in when the person needs a second factor, and it turns
// the pending sign-in into a session after a valid factor.
type Gate struct {
	cfg GateConfig
}

// NewGate returns a Gate. It returns ErrMissingDependency for a required
// dependency that is nil.
func NewGate(cfg GateConfig) (*Gate, error) {
	for name, missing := range map[string]bool{
		"policy": cfg.Policy == nil, "store": cfg.Store == nil, "TOTP store": cfg.TOTP == nil,
		"TOTP codes": cfg.Codes == nil, "person states": cfg.States == nil, "sessions": cfg.Sessions == nil,
		"sealer": cfg.Sealer == nil, "audit": cfg.Audit == nil,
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
	Method   mfa.FirstMethod
	// Generation is the session generation that the read of the password
	// returned.
	Generation uint64
	// Counts are the failure counts of the password. The gate clears them after
	// the session is stored: only the end of the full sign-in clears a count.
	Counts            []session.FailureCount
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

	cookie, err := g.cfg.Sealer.SealPending(ctx, session.PendingClaims{
		CreatedAt: at, ExpiresAt: expires, AuthTime: f.AuthTime, PrincipalID: f.PersonID, Provider: f.Provider,
		Restriction: session.RestrictionNone, Generation: f.Generation, RefreshKey: session.Thumbprint{},
		Counts: f.Counts,
	})
	if err != nil {
		return none, g.unavailable(ctx, base, f.PersonID, "the pending cookie cannot be sealed", err)
	}

	p := mfa.Pending{
		CreatedAt: at, ExpiresAt: expires, FirstAt: at, ID: ident.NewID(mfa.PendingIDPrefix), PersonID: f.PersonID,
		Method: f.Method, SourceIP: base.SourceIP, UserAgent: base.UserAgent, Failures: 0, EnrollsOnly: false,
	}

	denial := g.entry(base, f.PersonID, ActionSecondFactorRefused, audit.OutcomeDenied, "pending sign-in refused")
	if err := g.cfg.Store.CreatePending(ctx, p, digestOf(cookie), denial); err != nil {
		return none, fmt.Errorf("%w: store the pending sign-in: %w", mfa.ErrUnavailable, err)
	}

	// The person sees who has the password: a correct password with no second
	// factor after it leaves this entry.
	asked := g.entry(base, f.PersonID, ActionSecondFactorAsked, audit.OutcomeSuccess, "correct password")
	if _, err := g.cfg.Audit.AppendServer(ctx, asked); err != nil {
		return none, fmt.Errorf("%w: append the entry of the pending sign-in: %w", mfa.ErrUnavailable, err)
	}

	return PendingSignIn{ExpiresAt: expires, Cookie: cookie, Needed: true}, nil
}

// openPending is a pending sign-in that passed the seal and the store.
type openPending struct {
	claims  session.PendingClaims
	pending mfa.Pending
	digest  mfa.Digest
}

// PasskeyOptions starts the passkey ceremony of the pending sign-in of cookie
// and returns the JSON of the request options.
func (g *Gate) PasskeyOptions(ctx context.Context, base audit.Entry, cookie string) ([]byte, error) {
	o, err := g.open(ctx, base, cookie)
	if err != nil {
		return nil, err
	}

	if g.cfg.Assertions == nil {
		return nil, g.refuse(ctx, base, o.pending.PersonID, "the server has no passkeys")
	}

	options, err := g.cfg.Assertions.BeginAssertion(ctx, passkeyActor(base), mfa.CeremonySecondFactor, bindingOf(&o))
	if err != nil {
		// BeginAssertion wrote the entry of the refusal.
		return nil, factorError(err)
	}

	return options, nil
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
// the session. It counts the attempt before it checks the factor, so that
// parallel guesses never get more checks than the limit. It returns
// ErrSecondFactorFailed for a refusal, after the audit entry.
func (g *Gate) Finish(
	ctx context.Context, base audit.Entry, cookie string, answer *FactorAnswer,
) (SecondFactorSignIn, error) {
	var none SecondFactorSignIn

	o, err := g.open(ctx, base, cookie)
	if err != nil {
		return none, err
	}

	person := o.pending.PersonID

	counted := g.entry(base, person, ActionSecondFactorCounted, audit.OutcomeSuccess,
		"attempt counted before the check")

	n, err := g.cfg.Store.FailPending(ctx, o.digest, g.cfg.Sessions.Now(), counted)

	switch {
	case errors.Is(err, mfa.ErrNotFound), errors.Is(err, mfa.ErrVoid):
		return none, g.refuse(ctx, base, person, "the pending sign-in is used, expired or void")
	case err != nil:
		return none, g.unavailable(ctx, base, person, "the attempt cannot be counted", err)
	case n >= mfa.PendingMaxFailures:
		// This attempt made the pending sign-in void, so no factor can complete
		// it. Do not check the factor: a good recovery code would be lost.
		return none, g.refuse(ctx, base, person, "the pending sign-in reached the limit of attempts")
	}

	owner, err := g.person(ctx, base, &o)
	if err != nil {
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

// open returns the pending sign-in of cookie. The seal proves the person, the
// provider and the generation. The store proves that the pending sign-in was
// not used, did not expire and is not void.
func (g *Gate) open(ctx context.Context, base audit.Entry, cookie string) (openPending, error) {
	var none openPending

	at := g.cfg.Sessions.Now()

	claims, err := g.cfg.Sealer.OpenPending(ctx, cookie, at)
	if err != nil {
		return none, g.refuse(ctx, base, "", "no valid pending cookie")
	}

	digest := digestOf(cookie)

	p, err := g.cfg.Store.PendingByDigest(ctx, digest, at)

	switch {
	case errors.Is(err, mfa.ErrNotFound):
		return none, g.refuse(ctx, base, claims.PrincipalID, "the pending sign-in is used or expired")
	case errors.Is(err, mfa.ErrVoid):
		return none, g.refuse(ctx, base, claims.PrincipalID, "the pending sign-in is void")
	case err != nil:
		return none, g.unavailable(ctx, base, claims.PrincipalID, "the pending sign-in cannot be read", err)
	}

	// Defense in depth: Begin writes both from one value. This check stays so
	// that a changed row never gives the session of another person, and it does
	// not rely on the seal or on the store. A sign-in that can only enroll a
	// factor never gets a full session here.
	if p.PersonID == "" || p.PersonID != claims.PrincipalID || p.EnrollsOnly ||
		claims.Restriction != session.RestrictionNone || claims.Generation == 0 {
		return none, g.refuse(ctx, base, claims.PrincipalID, "the pending sign-in does not match its cookie")
	}

	return openPending{claims: claims, pending: p, digest: digest}, nil
}

// person returns the owner of the pending sign-in when the person can still
// sign in: the state did not change since the password.
func (g *Gate) person(ctx context.Context, base audit.Entry, o *openPending) (session.Owner, error) {
	var none session.Owner

	id := o.pending.PersonID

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
		return g.checkTOTP(ctx, base, o.pending.PersonID, answer.Code)
	case SecondFactorRecoveryCode:
		return g.checkRecoveryCode(ctx, base, o.pending.PersonID, answer.Code)
	case SecondFactorPasskey:
		if g.cfg.Assertions == nil {
			return g.refuse(ctx, base, o.pending.PersonID, "the server has no passkeys")
		}

		// FinishAssertion writes the entry of a refusal.
		_, err := g.cfg.Assertions.FinishAssertion(
			ctx, passkeyActor(base), mfa.CeremonySecondFactor, bindingOf(o), answer.Response,
		)

		return factorError(err)
	default:
		return g.refuse(ctx, base, o.pending.PersonID, "unknown method")
	}
}

// checkTOTP counts the attempt on the factor, compares the code, and accepts
// its time step once.
func (g *Gate) checkTOTP(ctx context.Context, base audit.Entry, person, code string) error {
	f, err := g.cfg.TOTP.TOTP(ctx, person)

	switch {
	case errors.Is(err, stepup.ErrNotFound):
		return g.refuse(ctx, base, person, "no TOTP factor")
	case err != nil:
		return g.unavailable(ctx, base, person, "the TOTP factor cannot be read", err)
	}

	at := g.cfg.Sessions.Now()
	ref := stepup.TOTPRef{PersonID: person, ID: f.ID}

	err = g.cfg.TOTP.FailSignInStep(ctx, ref, at,
		g.entry(base, person, ActionSecondFactorCounted, audit.OutcomeSuccess, "TOTP attempt counted before the check"),
		g.entry(base, person, ActionSecondFactorLocked, audit.OutcomeDenied, "too many TOTP attempts"))

	switch {
	case errors.Is(err, stepup.ErrLocked), errors.Is(err, stepup.ErrNotFound):
		return g.refuse(ctx, base, person, "the TOTP factor is locked or gone")
	case err != nil:
		return g.unavailable(ctx, base, person, "the TOTP attempt cannot be counted", err)
	}

	step, ok, err := g.cfg.Codes.Match(ctx, &f, code, at)

	switch {
	case err != nil:
		return g.unavailable(ctx, base, person, "the TOTP code cannot be checked", err)
	case !ok:
		return g.refuse(ctx, base, person, "wrong TOTP code")
	}

	err = g.cfg.TOTP.AcceptSignInStep(ctx, ref, step, at,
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

// complete stores the session in the transaction that deletes the pending
// sign-in.
func (g *Gate) complete(
	ctx context.Context, base audit.Entry, o *openPending, owner session.Owner, factor SecondFactor,
) (SecondFactorSignIn, error) {
	var none SecondFactorSignIn

	person := o.pending.PersonID

	e := base
	e.Subject = owner.Subject
	e.Action = session.ActionSignIn
	e.Changes = []audit.Change{
		{Key: "method", Old: nil, New: string(o.pending.Method), Layer: "", TakesEffect: ""},
		{Key: "secondFactor", Old: nil, New: string(factor), Layer: "", TakesEffect: ""},
	}

	sess, secret, err := g.cfg.Sessions.Draft(&e, &session.Start{
		AuthTime: o.claims.AuthTime, PrincipalID: person, Provider: o.claims.Provider, SourceIP: base.SourceIP,
		UserAgent: base.UserAgent, Generation: o.claims.Generation, Stored: false, Alert: nil,
	})
	if err != nil {
		return none, g.unavailable(ctx, base, person, "the session cannot be made", err)
	}

	c, err := mfa.NewCompletion(sess, session.DigestOf(secret), e)
	if err != nil {
		return none, g.unavailable(ctx, base, person, "the session cannot be made", err)
	}

	denial := g.entry(base, person, ActionSecondFactorRefused, audit.OutcomeDenied, "the session was refused")

	_, err = g.cfg.Store.CompletePending(ctx, o.digest, g.cfg.Sessions.Now(), &c, denial)

	switch {
	case err == nil:
		g.clearCounts(ctx, o.claims.Counts)

		return SecondFactorSignIn{Session: sess, Secret: secret, Method: o.pending.Method, Factor: factor}, nil
	case errors.Is(err, mfa.ErrNotFound), errors.Is(err, mfa.ErrVoid), errors.Is(err, mfa.ErrInvalid),
		errors.Is(err, session.ErrGenerationChanged), errors.Is(err, session.ErrPrincipalDisabled),
		errors.Is(err, session.ErrPrincipalNotFound):
		// The store wrote the entry of the refusal in its transaction.
		return none, ErrSecondFactorFailed
	default:
		return none, g.unavailable(ctx, base, person, "the session cannot be stored", err)
	}
}

// clearCounts clears the failure counts of the password after the session is
// stored. A failed clear leaves the count, which is the safe direction, so the
// sign-in still succeeds.
func (g *Gate) clearCounts(ctx context.Context, counts []session.FailureCount) {
	if g.cfg.Locks == nil {
		return
	}

	for _, c := range counts {
		if c.Name == "" {
			continue
		}

		for scope, sub := range map[string]string{
			authgate.ScopePassword: c.Source, authgate.ScopePasswordName: "",
		} {
			if err := g.cfg.Locks.ClearNameFailures(ctx, scope, c.Name, sub); err != nil {
				g.cfg.Log.WarnContext(ctx, "the counts of a sign-in were not cleared",
					slog.String("scope", scope), slog.String("error", err.Error()))
			}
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
	e.Changes = []audit.Change{{Key: "cause", Old: nil, New: cause, Layer: "", TakesEffect: ""}}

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

func (g *Gate) deny(ctx context.Context, e audit.Entry, err error) error {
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

func digestOf(cookie string) mfa.Digest {
	return mfa.DigestOf([]byte(cookie))
}

func bindingOf(o *openPending) Binding {
	return Binding{PersonID: o.pending.PersonID, PendingID: o.pending.ID}
}

func passkeyActor(base audit.Entry) Actor {
	return Actor{Entry: base, PrincipalID: "", SessionID: "", Caller: nil, SignedInAt: time.Time{}, Fresh: false}
}
