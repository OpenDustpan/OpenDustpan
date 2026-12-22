package sessionauth

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"opendustpan.org/opendustpan/pkg/localuser"
)

// Errors of the check of a sign-in for a fresh step.
var (
	// ErrSignInStale reports a sign-in that is older than the
	// fresh-authentication window.
	ErrSignInStale = errors.New("the sign-in of this console session is too old for this change")
	// ErrMFAOff is the answer of a StepRule while built-in MFA is off: the rule
	// has no verdict, and the age of the sign-in decides.
	ErrMFAOff = errors.New("built-in MFA is off")
)

// StepRule gives the verdict on the fresh fact of the sign-in in while
// built-in MFA is on, and ErrMFAOff while it is off. Any other error refuses
// the step.
type StepRule func(ctx context.Context, in SignIn, window time.Duration) (StepVerdict, error)

// FactorStepError is the refusal of a sign-in whose fresh fact does not count
// while built-in MFA is on, for example a sign-in with a password only of a
// person who has a second factor. Path starts a new sign-in, and it is empty
// when a new sign-in cannot give the step.
type FactorStepError struct {
	Path string
}

func (e *FactorStepError) Error() string {
	if e.Path == "" {
		return "this change needs a fresh step with a second factor, and this session cannot give one; " +
			"enroll a passkey, then do the step"
	}

	return "this change needs a recent sign-in with a second factor; sign in again, then repeat the change"
}

// SetStepRule sets the rule of built-in MFA. The server calls it once, before
// it serves a request. With no rule, the server has no built-in MFA.
func (c *Checker) SetStepRule(rule StepRule) { c.stepRule = rule }

// CheckSignIn returns nil when the sign-in in gives a fresh step under window.
//
// While built-in MFA is on, the kind of the fresh fact must count for the
// person (CheckStep), so a sign-in with a password only of a person with a
// second factor returns a *FactorStepError. While it is off, a sign-in whose
// age is over window returns ErrSignInStale. A rule that cannot answer returns
// its error, which refuses the step.
func (c *Checker) CheckSignIn(ctx context.Context, in SignIn, window time.Duration) error {
	if c.stepRule != nil {
		verdict, err := c.stepRule(ctx, in, window)

		switch {
		case errors.Is(err, ErrMFAOff):
			// The age of the sign-in decides below.
		case err != nil:
			return fmt.Errorf("check the fresh step: %w", err)
		default:
			return stepRefusal(in, verdict)
		}
	}

	// A sign-in after now has a negative age and is refused like an old one.
	if Fresh(c.Now(), in.At, window) {
		return nil
	}

	return ErrSignInStale
}

// stepRefusal returns the error of verdict. Only StepPassed gives nil.
func stepRefusal(in SignIn, verdict StepVerdict) error {
	switch verdict {
	case StepPassed:
		return nil
	case StepStale:
		return &FactorStepError{Path: signInPathOf(in.Provider)}
	case StepRefused, StepNoFactor:
		return &FactorStepError{Path: ""}
	default:
		// An unknown verdict gives no step (fail closed).
		return &FactorStepError{Path: ""}
	}
}

// signInPathOf returns the path of a new sign-in at provider. The password
// sign-in of a local user has no start route, so it gives the password route.
func signInPathOf(provider string) string {
	if provider == localuser.ProviderID {
		return LocalSignInPath
	}

	return SignInStartPrefix + url.PathEscape(provider) + "?fresh=1"
}
