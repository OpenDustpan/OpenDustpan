package problem

import (
	"errors"
	"net/http"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/sessionauth"
)

// FactorStep returns the 403 answer of a *sessionauth.FactorStepError in err,
// with the path that starts a new sign-in, and false for another error.
func FactorStep(err error) (Problem, bool) {
	step, ok := errors.AsType[*sessionauth.FactorStepError](err)
	if !ok {
		return Pass()
	}

	p := New(http.StatusForbidden, errcode.MFAFreshStepRequired, step.Error())
	// Without a path, no new sign-in gives the step, so the writer adds none.
	p.Reauthenticate, p.NoSignIn = step.Path, step.Path == ""

	return p, true
}
