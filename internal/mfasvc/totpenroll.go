package mfasvc

import (
	"context"
	"encoding/base32"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/internal/totp"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// Audit actions of the TOTP factor of a person. They are not authorization
// actions.
const (
	// ActionTOTPEnrolled is a new pending factor, which waits for its first
	// code.
	ActionTOTPEnrolled = "totp.enrolled"
	// ActionTOTPConfirmed is the first valid code, which makes the factor
	// active.
	ActionTOTPConfirmed = "totp.confirmed"
	// ActionTOTPRemoved is a remove of the active factor by its person.
	ActionTOTPRemoved = "totp.removed"
	// ActionTOTPRefused is an enroll, a confirm or a remove that changed no
	// factor, or a refused read of the factors.
	ActionTOTPRefused = "totp.refused"
)

// ErrBreakGlassFactor means that a break-glass account asked for a TOTP factor.
// Such an account signs in with its passkey only.
var ErrBreakGlassFactor = fmt.Errorf("%w: a break-glass account has a passkey only", mfa.ErrInvalid)

// TOTPPendingLife is how long a new factor waits for its first code.
const TOTPPendingLife = 10 * time.Minute

// totpIDPrefix is the prefix of the ID of a TOTP factor.
const totpIDPrefix = "tot-"

// TOTPSealer seals the secret of a new factor and checks a code against a
// sealed one. *totp.Codes meets it.
type TOTPSealer interface {
	TOTPCodes
	Seal(ctx context.Context, ref stepup.TOTPRef, secret []byte) ([]byte, error)
}

// CodeUser takes an enrollment code. *EnrollmentCodes meets it.
type CodeUser interface {
	Use(ctx context.Context, a *Actor, text string) error
}

// passkeyReader reads the passkeys of a person.
type passkeyReader interface {
	Passkeys(ctx context.Context, personID string) ([]mfa.Passkey, error)
}

// TOTPEnrollmentConfig holds the dependencies of a TOTPEnrollment. Now and Log
// may be nil. Every other field is required.
type TOTPEnrollmentConfig struct {
	TOTP     stepup.TOTPStore
	Passkeys passkeyReader
	Persons  PrincipalReader
	Codes    TOTPSealer
	// Policy tells if built-in MFA is on. While it is off, no code of an app
	// gives a fresh step. So a person whose only factor is an app could change
	// no factor again, and the service adds none.
	Policy mfa.PolicySource
	// Enrollment takes the enrollment code of a person with no factor.
	Enrollment CodeUser
	Audit      Auditor
	// Locks holds the count of wrong factors of each person. A wrong code of a
	// confirm counts there too.
	Locks FactorLocks
	Now   func() time.Time
	Log   *slog.Logger
}

// TOTPEnrollment adds the TOTP factor of a person in two steps: the enroll
// gives the secret, and the confirm proves that the app of the person has it.
// It also lists the factors of the person and removes the TOTP factor.
type TOTPEnrollment struct {
	guards

	cfg   TOTPEnrollmentConfig
	locks factorCounter
}

// NewTOTPEnrollment returns a TOTPEnrollment. It returns ErrMissingDependency
// for a required dependency that is nil.
func NewTOTPEnrollment(cfg TOTPEnrollmentConfig) (*TOTPEnrollment, error) {
	for name, missing := range map[string]bool{
		"TOTP store": cfg.TOTP == nil, "passkeys": cfg.Passkeys == nil, "TOTP codes": cfg.Codes == nil,
		"persons": cfg.Persons == nil, "policy": cfg.Policy == nil,
		"enrollment codes": cfg.Enrollment == nil, depAudit: cfg.Audit == nil, depLocks: cfg.Locks == nil,
	} {
		if missing {
			return nil, fmt.Errorf("%w: %s", ErrMissingDependency, name)
		}
	}

	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}

	return &TOTPEnrollment{
		audit: cfg.Audit, now: cfg.Now, log: cfg.Log, authz: nil, reach: nil, freshWindow: nil,
		cfg: cfg, locks: factorCounter{locks: cfg.Locks, now: cfg.Now},
	}, nil
}

// NewTOTP is a pending factor. Secret is the base32 text of its secret: the
// server cannot show it again.
type NewTOTP struct {
	ID        string
	Secret    string
	ExpiresAt time.Time
}

// Enroll makes a pending TOTP factor for the caller a and returns its secret.
// It never changes the active factor.
//
// The caller needs a fresh step, or, with no factor yet, an enrollment code. A
// person with a factor cannot use a code instead of the fresh step: else an
// administrator who issues a code could add a factor to that account. It
// returns sessionauth.ErrMFAOff while built-in MFA is off, ErrBreakGlassFactor for a
// break-glass account, mfa.ErrFreshStep, ErrSecondFactorFailed for a code that
// is not valid, or mfa.ErrUnavailable. Each refusal writes one denial entry.
func (s *TOTPEnrollment) Enroll(ctx context.Context, a *Actor, code string) (NewTOTP, error) {
	var none NewTOTP

	refused, err := s.checkCaller(ctx, a)
	if err != nil {
		return none, err
	}

	if openErr := s.checkOpen(ctx, a, refused); openErr != nil {
		return none, openErr
	}

	if proofErr := s.prove(ctx, a, refused, code); proofErr != nil {
		return none, proofErr
	}

	secret, err := totp.NewSecret()
	if err != nil {
		return none, s.unavailable(ctx, a, refused, "no secret can be made", err)
	}

	ref := stepup.TOTPRef{PersonID: a.PrincipalID, ID: ident.NewID(totpIDPrefix)}

	sealed, err := s.cfg.Codes.Seal(ctx, ref, secret)
	if err != nil {
		return none, s.unavailable(ctx, a, refused, "the secret cannot be sealed", err)
	}

	until := s.now().Add(TOTPPendingLife)
	factor := stepup.TOTP{
		ID: ref.ID, PersonID: ref.PersonID, Sealed: sealed, Pending: true, PendingUntil: until, LastStep: 0,
		Failures: 0, LockedUntil: time.Time{}, Disabled: false,
	}

	err = s.cfg.TOTP.EnrollTOTP(ctx, factor, s.success(a, ActionTOTPEnrolled, ref.ID),
		s.denied(a, "the store refused the factor"))

	switch {
	case err == nil:
	case errors.Is(err, stepup.ErrInvalid):
		// The store wrote the denial in its transaction.
		return none, fmt.Errorf("%w: enroll the factor: %w", mfa.ErrInvalid, err)
	default:
		return none, s.unavailable(ctx, a, refused, "the factor cannot be stored", err)
	}

	return NewTOTP{
		ID: ref.ID, Secret: base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secret), ExpiresAt: until,
	}, nil
}

// ConfirmTOTPInput is the first code of the pending factor ID. Generation is
// the session generation of the sign-in of the caller, and is required.
type ConfirmTOTPInput struct {
	ID         string
	Code       string
	Generation uint64
}

// Confirm makes the pending factor of the caller a active when the code is
// valid, and returns the new session generation of the person. It ends every
// session of the person, also the one of the caller, who gets new cookies with
// the new generation.
//
// The attempt counts in the factor lock before the check. The code of the
// confirm works once: the store records its step. It returns
// ErrSecondFactorFailed for a wrong code, a factor that is not the pending one
// or expired, and a person whose factors are locked. It returns
// sessionauth.ErrMFAOff, ErrBreakGlassFactor and localuser.ErrDemoFixed as Enroll
// does. It returns
// mfa.ErrFreshStep for a person who got a factor after the enroll and has no
// fresh step, session.ErrGenerationChanged for a sign-in that ended, and
// mfa.ErrUnavailable. Each refusal writes one denial entry.
func (s *TOTPEnrollment) Confirm(ctx context.Context, a *Actor, in ConfirmTOTPInput) (uint64, error) {
	refused, err := s.checkCaller(ctx, a)
	if err != nil {
		return 0, err
	}

	setup, err := s.prepareConfirm(ctx, a, refused, in)
	if err != nil {
		return 0, err
	}

	g, err := s.cfg.TOTP.ConfirmTOTP(
		ctx,
		stepup.TOTPConfirm{
			PersonID: a.PrincipalID, ID: in.ID, Step: setup.step, At: s.now(), Generation: in.Generation,
		},
		setup.confirmed, s.denied(a, "no such pending factor"),
	)

	switch {
	case err == nil:
		return g, nil
	case errors.Is(err, stepup.ErrNotFound), errors.Is(err, stepup.ErrExpired), errors.Is(err, stepup.ErrInvalid):
		// The store wrote the denial in its transaction.
		return 0, ErrSecondFactorFailed
	case errors.Is(err, session.ErrGenerationChanged):
		return 0, s.refuse(ctx, a.Entry, refused, "the sign-in ended", session.ErrGenerationChanged)
	default:
		return 0, s.unavailable(ctx, a, refused, "the factor cannot be stored", err)
	}
}

// Factors returns the passkeys and the active TOTP factor of the caller a. A
// pending TOTP factor is not in the list. It returns mfa.ErrWrongPerson for a
// caller with no person or no session, and mfa.ErrUnavailable. Each refusal
// writes one denial entry.
func (s *TOTPEnrollment) Factors(ctx context.Context, a *Actor) ([]Factor, error) {
	refused, err := s.checkCaller(ctx, a)
	if err != nil {
		return nil, err
	}

	keys, err := s.cfg.Passkeys.Passkeys(ctx, a.PrincipalID)
	if err != nil {
		return nil, s.unavailable(ctx, a, refused, "the factors cannot be read", err)
	}

	out := make([]Factor, 0, len(keys)+1)
	for i := range keys {
		out = append(out, Factor{
			ID: keys[i].ID, Kind: FactorKindPasskey, Name: keys[i].Name, Suspended: !keys[i].SuspendedAt.IsZero(),
		})
	}

	f, err := s.cfg.TOTP.TOTP(ctx, a.PrincipalID)

	switch {
	case err == nil:
		return append(out, Factor{ID: f.ID, Kind: FactorKindTOTP, Name: "", Suspended: f.Disabled}), nil
	case errors.Is(err, stepup.ErrNotFound):
		return out, nil
	default:
		return nil, s.unavailable(ctx, a, refused, "the factors cannot be read", err)
	}
}

// Remove deletes the active TOTP factor id of the caller a, and returns the new
// session generation of the person. generation is the one of the sign-in of the
// caller, and is required. The remove ends every session of the person, also
// the one of the caller, who gets new cookies with the new generation.
//
// It needs a fresh step, whatever the settings are. It returns
// mfa.ErrFreshStep, mfa.ErrNotFound for an ID that is not the active factor of
// the person, session.ErrGenerationChanged for a sign-in that ended, and
// mfa.ErrUnavailable. Each refusal writes one denial entry.
func (s *TOTPEnrollment) Remove(ctx context.Context, a *Actor, id string, generation uint64) (uint64, error) {
	refused, err := s.checkCaller(ctx, a)
	if err != nil {
		return 0, err
	}

	// Defense in depth: the route checks the fresh step too. This check stays so
	// that a caller with no fresh step removes nothing.
	if !a.Fresh {
		return 0, s.refuse(ctx, a.Entry, refused, "no fresh step", mfa.ErrFreshStep)
	}

	// Defense in depth: the HTTP adapter passes the generation of the session
	// that it authenticated, never 0. This check stays so that a caller with no
	// generation never makes an unconditional change.
	if generation == 0 {
		return 0, s.refuse(ctx, a.Entry, refused, "no session generation", session.ErrGenerationChanged)
	}

	// Defense in depth: the handler and the store check the ID too. This check
	// stays so that no ID that no factor can have reaches the audit entry.
	if !ident.Valid(id, mfa.MaxIDLength) {
		return 0, s.refuse(ctx, a.Entry, refused, "the factor ID is not valid", mfa.ErrNotFound)
	}

	g, err := s.cfg.TOTP.RemoveTOTP(
		ctx, stepup.TOTPRemoval{PersonID: a.PrincipalID, ID: id, Generation: generation},
		s.success(a, ActionTOTPRemoved, id), s.denied(a, "no such factor"),
	)

	switch {
	case err == nil:
		return g, nil
	case errors.Is(err, stepup.ErrNotFound), errors.Is(err, stepup.ErrInvalid):
		// The store wrote the denial in its transaction.
		return 0, mfa.ErrNotFound
	case errors.Is(err, session.ErrGenerationChanged):
		return 0, s.refuse(ctx, a.Entry, refused, "the sign-in ended", session.ErrGenerationChanged)
	default:
		return 0, s.unavailable(ctx, a, refused, "the factor cannot be removed", err)
	}
}

// confirmed returns the entry of a confirm of the factor id. It names the active
// factor that the confirm replaces.
func (s *TOTPEnrollment) confirmed(ctx context.Context, a *Actor, id string) (audit.Entry, error) {
	e := s.success(a, ActionTOTPConfirmed, id)

	old, err := s.cfg.TOTP.TOTP(ctx, a.PrincipalID)

	switch {
	case err == nil:
		e.Changes[0].Old = &old.ID
	case errors.Is(err, stepup.ErrNotFound):
	default:
		return e, fmt.Errorf("read the TOTP factor: %w", err)
	}

	return e, nil
}

// checkOpen refuses while built-in MFA is off, refuses a break-glass account,
// which signs in with its passkey only, and refuses the demo person. A setting or a person that
// cannot be read refuses.
func (s *TOTPEnrollment) checkOpen(ctx context.Context, a *Actor, refused target) error {
	policy, err := s.cfg.Policy.Policy(ctx)
	if err != nil {
		return s.unavailable(ctx, a, refused, "the MFA settings cannot be read", err)
	}

	if !policy.Enabled {
		return s.refuse(ctx, a.Entry, refused, "built-in MFA is off", sessionauth.ErrMFAOff)
	}

	p, err := s.cfg.Persons.GetPrincipal(ctx, a.PrincipalID)
	if err != nil {
		return s.unavailable(ctx, a, refused, "the person cannot be read", err)
	}

	// Defense in depth: the store refuses a break-glass account too, and such an
	// account has a passkey, so it needs a fresh step. This check does not rely
	// on them.
	if p.BreakGlass {
		return s.refuse(ctx, a.Entry, refused, "the person is a break-glass account", ErrBreakGlassFactor)
	}

	// Each user of a demo installation knows the password of the demo person.
	// With a factor, one of them could lock the others out.
	//
	// Defense in depth: the store refuses the demo person too. This check does
	// not rely on it.
	if p.Subject == principal.DemoSubject {
		return s.refuse(ctx, a.Entry, refused, "the person is the demo person", localuser.ErrDemoFixed)
	}

	return nil
}

// Factor kinds of a list.
const (
	FactorKindPasskey = "passkey"
	FactorKindTOTP    = "totp"
)

// Factor is one second factor of a person. It holds no secret and no key.
// Suspended reports a factor that the server refuses. Name is empty for a TOTP
// factor.
type Factor struct {
	ID        string
	Kind      string
	Name      string
	Suspended bool
}

// confirmSetup holds the checked values that the confirm of a code writes.
type confirmSetup struct {
	step      int64
	confirmed audit.Entry
}

// prepareConfirm checks the open enrollment setting, the generation, the fresh
// step and the code of in, and reads the entry of the active factor.
func (s *TOTPEnrollment) prepareConfirm(
	ctx context.Context, a *Actor, refused target, in ConfirmTOTPInput,
) (confirmSetup, error) {
	// Defense in depth: the enroll checked the same. This check stays for a
	// change of the setting or of the account after the enroll.
	if openErr := s.checkOpen(ctx, a, refused); openErr != nil {
		return confirmSetup{}, openErr
	}

	// Defense in depth: the HTTP adapter passes the generation of the session
	// that it authenticated, never 0. This check stays so that a caller with no
	// generation never makes an unconditional change.
	if in.Generation == 0 {
		return confirmSetup{}, s.refuse(ctx, a.Entry, refused, "no session generation", session.ErrGenerationChanged)
	}

	// The enroll already asked for the proof. This check stays for a person who
	// got another factor after the enroll: a change now needs that factor.
	has, err := hasFactor(ctx, s.cfg.Passkeys, s.cfg.TOTP, a.PrincipalID)
	if err != nil {
		return confirmSetup{}, s.unavailable(ctx, a, refused, "the factors cannot be read", err)
	}

	if has && !a.Fresh {
		return confirmSetup{}, s.refuse(ctx, a.Entry, refused, "no fresh step", mfa.ErrFreshStep)
	}

	step, err := s.match(ctx, a, refused, in)
	if err != nil {
		return confirmSetup{}, err
	}

	confirmed, err := s.confirmed(ctx, a, in.ID)
	if err != nil {
		return confirmSetup{}, s.unavailable(ctx, a, refused, "the active factor cannot be read", err)
	}

	return confirmSetup{step: step, confirmed: confirmed}, nil
}

// match counts the attempt, and returns the time step of the code when it is a
// code of the pending factor of in.
func (s *TOTPEnrollment) match(ctx context.Context, a *Actor, refused target, in ConfirmTOTPInput) (int64, error) {
	err := s.locks.add(ctx, a.Entry, a.PrincipalID)

	switch {
	case err == nil:
	case errors.Is(err, authgate.ErrNameLocked):
		return 0, s.refuse(ctx, a.Entry, refused, "the factors of the person are locked", ErrSecondFactorFailed)
	default:
		return 0, s.unavailable(ctx, a, refused, "the factor lock cannot be written", err)
	}

	f, err := s.cfg.TOTP.PendingTOTP(ctx, a.PrincipalID)

	switch {
	case err == nil:
	case errors.Is(err, stepup.ErrNotFound):
		return 0, s.refuse(ctx, a.Entry, refused, "no such pending factor", ErrSecondFactorFailed)
	default:
		return 0, s.unavailable(ctx, a, refused, "the pending factor cannot be read", err)
	}

	if f.ID != in.ID {
		return 0, s.refuse(ctx, a.Entry, refused, "no such pending factor", ErrSecondFactorFailed)
	}

	step, ok, err := s.cfg.Codes.Match(ctx, &f, in.Code, s.now())
	if err != nil {
		return 0, s.unavailable(ctx, a, refused, "the code cannot be checked", err)
	}

	if !ok {
		return 0, s.refuse(ctx, a.Entry, refused, "wrong TOTP code", ErrSecondFactorFailed)
	}

	return step, nil
}

// checkCaller refuses a caller with no person or no session, and returns the
// target of the later refusals. Defense in depth: the route needs a session of
// a person too. This check does not rely on it.
func (s *TOTPEnrollment) checkCaller(ctx context.Context, a *Actor) (target, error) {
	if a == nil {
		return target{action: "", object: ""}, s.refuseNilActor(ctx, ActionTOTPRefused)
	}

	if a.PrincipalID == "" || a.SessionID == "" {
		return target{action: "", object: ""}, s.refuse(ctx, a.Entry, on(ActionTOTPRefused, unknownPerson),
			"not the own account in a session", mfa.ErrWrongPerson)
	}

	return on(ActionTOTPRefused, principal.Ref(a.PrincipalID)), nil
}

// prove checks the proof of an enroll: a fresh step, or the enrollment code of
// a person with no factor.
func (s *TOTPEnrollment) prove(ctx context.Context, a *Actor, refused target, code string) error {
	if a.Fresh {
		return nil
	}

	has, err := hasFactor(ctx, s.cfg.Passkeys, s.cfg.TOTP, a.PrincipalID)
	if err != nil {
		return s.unavailable(ctx, a, refused, "the factors cannot be read", err)
	}

	if has || code == "" {
		return s.refuse(ctx, a.Entry, refused, "no fresh step", mfa.ErrFreshStep)
	}

	return s.cfg.Enrollment.Use(ctx, a, code)
}

// unavailable refuses because a dependency failed with err.
func (s *TOTPEnrollment) unavailable(ctx context.Context, a *Actor, refused target, cause string, err error) error {
	return s.refuse(ctx, a.Entry, refused, cause, fmt.Errorf("%w: %s: %w", mfa.ErrUnavailable, cause, err))
}

// success returns the entry of action on the factor id of the caller a.
func (s *TOTPEnrollment) success(a *Actor, action, id string) audit.Entry {
	e := s.entry(a.Entry, action, principal.Ref(a.PrincipalID), audit.KindSecurity, audit.OutcomeSuccess)
	e.Changes = []audit.Change{{Key: "totpFactor", Old: nil, New: id, Layer: "", TakesEffect: ""}}

	if action == ActionTOTPRemoved {
		e.Changes[0].Old, e.Changes[0].New = &id, ""
	}

	return e
}

// denied returns the entry of a refusal that the store writes in its
// transaction.
func (s *TOTPEnrollment) denied(a *Actor, cause string) audit.Entry {
	e := s.entry(a.Entry, ActionTOTPRefused, principal.Ref(a.PrincipalID), audit.KindSecurity, audit.OutcomeDenied)
	e.Changes = []audit.Change{{Key: causeKey, Old: nil, New: cause, Layer: "", TakesEffect: ""}}

	return e
}

// hasFactor reports whether the person has a passkey or an active TOTP factor.
// A suspended passkey and a disabled TOTP factor count: a factor that stops
// working must never open the way of a person with no factor.
func hasFactor(ctx context.Context, keys passkeyReader, codes stepup.TOTPStore, personID string) (bool, error) {
	own, err := keys.Passkeys(ctx, personID)
	if err != nil {
		return false, fmt.Errorf("read the passkeys: %w", err)
	}

	if len(own) > 0 {
		return true, nil
	}

	_, err = codes.TOTP(ctx, personID)

	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, stepup.ErrNotFound):
		return false, nil
	default:
		return false, fmt.Errorf("read the TOTP factor: %w", err)
	}
}
