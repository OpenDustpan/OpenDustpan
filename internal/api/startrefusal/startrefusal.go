// Package startrefusal answers a job start that an attached profile of the unit
// refuses. Each API that starts a job uses it, so that all of them give one
// answer and one audit reason.
package startrefusal

import (
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/refusal"
)

// Classify answers a start that a profile of the unit refuses, and
// false for any other error. The text names the attachment or the profile, and
// never a value.
func Classify(err error) (problem.Problem, bool) {
	if status, code, ok := refusal.ProfileStart(err); ok {
		return problem.Refused(err, status, code), true
	}
	return problem.Pass()
}

// KeepDenied answers the refusal of the authority of an attachment, and false
// for any other error. This refusal wraps a denial. The authority is not the
// caller, so the standard answer would send the caller to ask for an action that
// does not help.
func KeepDenied(err error) (problem.Problem, bool) {
	if refusal.OnlyAuthorityDenied(err) {
		return Classify(err)
	}

	return problem.Pass()
}
