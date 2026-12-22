package sessionauth

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"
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
type StepRule func(ctx context.Context, in SignIn, window time.Duration) (StepAnswer, error)

// StepAnswer is the answer of a StepRule. Path starts a new sign-in that gives
// the step (NewSignInPath).
type StepAnswer struct {
	Path    string
	Verdict StepVerdict
}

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
		answer, err := c.stepRule(ctx, in, window)

		switch {
		case errors.Is(err, ErrMFAOff):
			// The age of the sign-in decides below.
		case err != nil:
			return fmt.Errorf("check the fresh step: %w", err)
		default:
			return stepRefusal(answer)
		}
	}

	// A sign-in after now has a negative age and is refused like an old one.
	if Fresh(c.Now(), in.At, window) {
		return nil
	}

	return ErrSignInStale
}

// stepRefusal returns the error of answer. Only StepPassed gives nil.
func stepRefusal(answer StepAnswer) error {
	switch answer.Verdict {
	case StepPassed:
		return nil
	case StepStale:
		return &FactorStepError{Path: answer.Path}
	case StepRefused, StepNoFactor:
	default:
		// An unknown verdict gives no step either (fail closed).
	}

	return &FactorStepError{Path: ""}
}

// NewSignInPath returns the path of a new sign-in at provider that gives a
// fresh step to the person of facts, or "" when no sign-in gives one.
//
// A password sign-in asks for the second factor while built-in MFA is on, and
// it takes each kind of factor. While built-in MFA is off, a password of a
// person with a factor gives no step, so the person signs in with a passkey. A
// plain OAuth 2.0 sign-in never gives a step.
func NewSignInPath(facts StepFacts, provider string) string {
	password := facts.MFAOn || !facts.HasFactor

	switch facts.Method {
	case StepMethodSSO:
		return SignInStartPrefix + url.PathEscape(provider) + "?fresh=1"
	case StepMethodLocal:
		if password {
			return LocalSignInPath
		}

		return PasskeySignInPath
	case StepMethodDirectory:
		if password {
			return directorySignInPrefix + url.PathEscape(provider) + "/password"
		}

		return PasskeySignInPath
	case StepMethodOwnFactor:
		return PasskeySignInPath
	case StepMethodUnknown:
	default:
		// An unknown method gives no step either (fail closed).
	}

	return ""
}
