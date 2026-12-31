package jobs

import (
	"context"
	"errors"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/refusal"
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
	windowFreshMessage     = "The approval needs a newer fresh step. Sign in again with a passkey, then approve again. " +
		"Read freshAuthSeconds of each gate in the job document. " + enrollFactorText
	windowProviderMessage = "The approval needs a newer fresh step. Sign in again at the identity provider, then approve " +
		"again. Read freshAuthSeconds of each gate in the job document."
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

// staleStepOf returns the refusal that err holds. An error with no such refusal
// gets the text of the approval of a destroy and no path.
func staleStepOf(err error) staleStepError {
	if stale, ok := errors.AsType[staleStepError](err); ok {
		return stale
	}

	return staleStepError{message: destroyFreshMessage, path: ""}
}

// approvalStepError adds the path of the step to the refusal of an approval. The
// approval of a destroy counts only a factor, so its path is the passkey sign-in
// for every session: a new sign-in at an identity provider or with a password
// alone gets the same refusal again. The window of a requirement accepts the step
// of an identity provider too. The refusal of a machine names the requirement and no
// path, because a machine cannot give a step.
func approvalStepError(ctx context.Context, err error, t *target) error {
	if !errors.Is(err, job.ErrAuthStale) {
		return err
	}

	if errors.Is(err, job.ErrMachineWindow) {
		// Defense in depth: the service cuts the names of the requirements. This
		// clean stays so that a long name or a control character in the error
		// never reaches the answer, and it does not rely on the service.
		return staleStepError{
			message: refusal.Clean(problem.Detail(err, job.ErrMachineWindow), problem.MaxMessageBytes), path: "",
		}
	}

	stale := staleStepError{message: destroyFreshMessage, path: ""}
	if t.signIn != nil {
		stale.path = sessionauth.FactorSignInPath
	}

	if !errors.Is(err, job.ErrStepWindow) {
		return stale
	}

	stale.message = windowFreshMessage

	if t.signIn != nil && t.job.Spec.Operation != job.OperationDestroy {
		stale.path = t.signIn.StepPath(ctx)
	}

	if stale.path != sessionauth.FactorSignInPath && stale.path != "" {
		stale.message = windowProviderMessage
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
