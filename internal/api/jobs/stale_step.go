package jobs

import (
	"context"
	"errors"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/job"
)

// The refusals of a verdict with no fresh step. Each one names the steps that
// the route accepts and the ways to enroll a first factor. It contains no
// request data or authentication detail.
const (
	destroyFreshMessage    = "Destroy approval needs a fresh step. Sign in again with a passkey. " + enrollFactorText
	confirmFreshMessage    = "This confirmation needs a fresh step. Sign in again with a passkey. " + enrollFactorText
	confirmProviderMessage = "This confirmation needs a fresh step. Sign in again at the identity provider."
	enrollFactorText       = "With no factor, open the factor enrollment page. Use an email code, a Git host key, or an " +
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
	if t.signIn != nil {
		stale.path = sessionauth.FactorSignInPath
	}

	return stale
}

// confirmStepError adds the path of the step to the refusal of a confirmation. A
// new sign-in counts here only when the identity provider of the session gives
// the time of the authentication. Every other session gets the passkey sign-in.
func confirmStepError(ctx context.Context, err error, t *target) error {
	if !errors.Is(err, job.ErrAuthStale) {
		return err
	}

	stale := staleStepError{message: confirmFreshMessage, path: ""}
	if t.signIn != nil {
		stale.path = t.signIn.StepPath(ctx)
	}

	if stale.path != sessionauth.FactorSignInPath && stale.path != "" {
		stale.message = confirmProviderMessage
	}

	return stale
}
