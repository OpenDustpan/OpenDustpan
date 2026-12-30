package sessionauth

import (
	"context"
	"errors"
	"time"

	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// StepMethod is the group of sign-in methods that decides which kinds of a
// fresh fact give a fresh step to a session.
type StepMethod int

// Groups of sign-in methods. The zero value is an unknown method, which gives
// no fresh step.
const (
	// StepMethodUnknown is a provider that the server does not know, or a
	// method with no rule. It gives no fresh step.
	StepMethodUnknown StepMethod = iota
	// StepMethodLocal is the password or a passkey of a local user.
	StepMethodLocal
	// StepMethodDirectory is a password that a directory (LDAP) checked.
	StepMethodDirectory
	// StepMethodSSO is OIDC, SAML or CAS: the identity provider gives the
	// time of its own new authentication.
	StepMethodSSO
	// StepMethodOwnFactor is plain OAuth 2.0 or the trusted header of a
	// proxy: only a factor that the person enrolled with the server gives
	// a fresh step.
	StepMethodOwnFactor
)

// StepMethodOf returns the group of the method kind k. An unknown kind
// returns StepMethodUnknown.
func StepMethodOf(k session.MethodKind) StepMethod {
	switch k {
	case session.MethodLocalPassword, session.MethodPasskey:
		return StepMethodLocal
	case session.MethodLDAP:
		return StepMethodDirectory
	case session.MethodOIDC, session.MethodSAML, session.MethodCAS:
		return StepMethodSSO
	case session.MethodOAuth, session.MethodHeader:
		return StepMethodOwnFactor
	default:
		return StepMethodUnknown
	}
}

// StepFacts are the facts about a session, its person and the installation
// that decide whether a fresh fact gives a fresh step.
type StepFacts struct {
	// Owner is the kind of the principal that owns the session. Only a
	// person gets a fresh step.
	Owner principal.Kind
	// Method is the group of the sign-in method of the session.
	Method StepMethod
	// HasFactor reports that the person has enrolled a factor with the
	// server: a passkey, a TOTP code or an SSH key.
	HasFactor bool
	// SSOProviderExists reports that the installation has a sign-in provider
	// of an identity provider.
	SSOProviderExists bool
	// RequireForAll is the effective value of the setting mfa.requireForAll.
	RequireForAll bool
	// MFAOn is the effective value of the setting mfa.enabled. It changes no
	// verdict, only the path of the new sign-in (NewSignInPath).
	MFAOn bool
}

// passwordCounts reports whether a fresh fact of the kind password gives a
// fresh step: only for a local or directory password of a person with no
// factor, in an installation with no SSO provider, where MFA is not required
// for all.
func (s StepFacts) passwordCounts() bool {
	local := s.Method == StepMethodLocal || s.Method == StepMethodDirectory

	return local && !s.HasFactor && !s.SSOProviderExists && !s.RequireForAll
}

// StepVerdict is the answer of CheckStep.
type StepVerdict int

// Verdicts of CheckStep. The zero value refuses.
const (
	// StepRefused refuses the step: the session cannot give one, for
	// example the session of an agent or of an unknown method.
	StepRefused StepVerdict = iota
	// StepPassed is a fresh step.
	StepPassed
	// StepStale asks for a new step: a step of a kind that counts exists
	// for the person, but the fact is missing, old or of another kind.
	StepStale
	// StepNoFactor refuses the step because the person has no step that
	// counts: the person must enroll a factor first.
	StepNoFactor
)

// CheckStep reports whether the fresh fact f of a session gives a fresh step
// at now under window, with the facts s. A fact counts only when its kind
// counts for the method of the session:
//
//   - passkey and mfa count for each method of a person;
//   - sso counts for OIDC, SAML and CAS only;
//   - password counts only for a local or directory password of a person
//     with no factor, in an installation with no SSO provider, where MFA is
//     not required for all.
//
// The session of a principal that is not a person, for example an agent,
// never gets a step. A window of 0, a fact after now, and a fact older than
// window do not pass.
func CheckStep(f FreshFact, s StepFacts, now time.Time, window time.Duration) StepVerdict {
	// Defense in depth: the session checker gives a session only to a
	// person, and the sign-in refuses other kinds. This check stays, so
	// that an agent never gets a step if those change, and it does not rely
	// on them.
	if s.Owner != principal.KindPerson || s.Method == StepMethodUnknown {
		return StepRefused
	}

	if kindCounts(f.Kind, s) && Fresh(now, f.At, window) {
		return StepPassed
	}

	if hasStep(s) {
		return StepStale
	}

	return StepNoFactor
}

// kindCounts reports whether a fact of the kind k gives a fresh step to a
// session with the facts s.
func kindCounts(k session.FreshKind, s StepFacts) bool {
	switch k {
	case session.FreshPasskey, session.FreshMFA:
		// Defense in depth: the sign-in gives these kinds only after a
		// factor that the person holds. A person whose factors are all gone
		// keeps the fact until the session generation ends it.
		return true
	case session.FreshSSO:
		return s.Method == StepMethodSSO
	case session.FreshPassword:
		return s.passwordCounts()
	case session.FreshNone:
		// No fact gives no step.
	default:
		// A kind of another version gives no step.
		return false
	}

	return false
}

// hasStep reports whether a person with the facts s can do a step that
// counts: a factor, a new authentication at an SSO provider, or a password
// that counts.
func hasStep(s StepFacts) bool {
	return s.HasFactor || s.Method == StepMethodSSO || s.passwordCounts()
}

// ErrNoStepCheck is the answer of RequireStep for a context with no step check.
var ErrNoStepCheck = errors.New("the request has no check of a fresh step")

// stepCheckKey carries the step check of a request.
type stepCheckKey struct{}

// WithStepCheck returns ctx with check, the check that an HTTP handler runs for
// a fresh step of the session of the request. A service runs it with
// RequireStep, only for a change that needs the step.
func WithStepCheck(ctx context.Context, check func() error) context.Context {
	return context.WithValue(ctx, stepCheckKey{}, check)
}

// RequireStep runs the check that WithStepCheck set, and returns its refusal. It
// returns ErrNoStepCheck for a context that has none: the time of a sign-in
// alone does not say that the sign-in was a fresh step.
func RequireStep(ctx context.Context) error {
	check, ok := ctx.Value(stepCheckKey{}).(func() error)
	if !ok || check == nil {
		return ErrNoStepCheck
	}

	return check()
}
