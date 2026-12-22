package jobs

import (
	"errors"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/localuser"
)

// The refusals of a verdict with no fresh step. Each one names the steps that
// the route accepts and the ways to enroll a first factor. It contains no
// request data or authentication detail.
const (
	destroyFreshMessage = "Destroy approval needs a fresh step. Sign in again with a passkey, or with a password " +
		"and a second factor. " + enrollFactorText
	confirmFreshMessage = "This confirmation needs a fresh step. Sign in again at the identity provider, or with a " +
		"passkey. " + enrollFactorText
	enrollFactorText = "With no factor, open the factor enrollment page. Use an email code, a Git host key, or an " +
		"administrator code."
)

// staleStepError is the refusal of a verdict with no fresh step. path starts a
// sign-in that gives a step that the route accepts. It is "" for a request
// with no console session, because a sign-in does not help an access token.
type staleStepError struct {
	message string
	path    string
}

func (e staleStepError) Error() string { return e.message }

// Unwrap returns job.ErrAuthStale.
func (staleStepError) Unwrap() error { return job.ErrAuthStale }

// staleStepProblem returns the answer to a verdict with no fresh step.
func staleStepProblem(err error) problem.Problem {
	stale, ok := errors.AsType[staleStepError](err)
	if !ok {
		return problem.New(http.StatusForbidden, errcode.MFAFreshStepRequired, destroyFreshMessage)
	}

	p := problem.New(http.StatusForbidden, errcode.MFAFreshStepRequired, stale.message)
	p.Reauthenticate = stale.path

	return p
}

// approvalStepError adds the path of the step to the refusal of the approval
// of a destroy. The path is the passkey sign-in for every session: only a
// factor counts here, so a new sign-in at an identity provider or with a
// password alone gets the same refusal again.
func approvalStepError(err error, t *target) error {
	if !errors.Is(err, job.ErrAuthStale) {
		return err
	}

	stale := staleStepError{message: destroyFreshMessage, path: ""}
	if t.sessionOwner != nil {
		stale.path = sessionauth.FactorSignInPath
	}

	return stale
}

// confirmStepError adds the path of the step to the refusal of a confirmation.
// A new sign-in at the identity provider of the session counts here. A
// password alone does not, so a local user gets the passkey sign-in.
func confirmStepError(err error, t *target) error {
	if !errors.Is(err, job.ErrAuthStale) {
		return err
	}

	stale := staleStepError{message: confirmFreshMessage, path: ""}

	switch {
	case t.sessionOwner == nil:
		// No console session: the refusal names no path.
	case t.provider == localuser.ProviderID:
		stale.path = sessionauth.FactorSignInPath
	default:
		stale.path = sessionauth.FreshSignInPath(t.provider)
	}

	return stale
}
