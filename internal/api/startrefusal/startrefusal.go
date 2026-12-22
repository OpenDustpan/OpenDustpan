// Package startrefusal answers a job start that an attached profile of the unit
// refuses. Each API that starts a job uses it, so that all of them give one
// answer and one audit reason.
package startrefusal

import (
	"errors"
	"net/http"
	"strings"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/profile"
)

// Reasons of the audit entries of a start that a profile of the unit refuses.
const (
	reasonWithheld = "the code is not a protected branch of the repository of the unit, and a profile covers the unit"
	reasonProfile  = "a job cannot open a profile of the unit"
	reasonGate     = "an enforced gate covers the unit"
)

// profileRefusal is the answer to one refusal of the profiles of a unit.
type profileRefusal struct {
	err    error
	code   string
	status int
}

// profileRefusals returns each refusal of the profiles of a unit, in the order
// of the match. An error can wrap two of them, so the narrow ones come first.
func profileRefusals() []profileRefusal {
	return []profileRefusal{
		{profile.ErrAttachmentAuthority, errcode.ProfileAttachmentAuthority, http.StatusForbidden},
		{profile.ErrRetracted, errcode.ProfileRetracted, http.StatusConflict},
		{profile.ErrSecretVariable, errcode.ProfileSecretVariable, http.StatusUnprocessableEntity},
		{profile.ErrProvider, errcode.ProfileProvider, http.StatusUnprocessableEntity},
		{profile.ErrNeverStore, errcode.ProfileNeverStore, http.StatusUnprocessableEntity},
		{profile.ErrFinal, errcode.ProfileFinal, http.StatusUnprocessableEntity},
		{profile.ErrImportCycle, errcode.ProfileImportCycle, http.StatusUnprocessableEntity},
		{profile.ErrReference, errcode.ProfileReference, http.StatusUnprocessableEntity},
		{profile.ErrLimit, errcode.ProfileLimit, http.StatusUnprocessableEntity},
		{profile.ErrNotFound, errcode.ProfileNotFound, http.StatusNotFound},
		{profile.ErrInvalid, errcode.ProfileInvalid, http.StatusBadRequest},
	}
}

// Classify answers a start that a profile of the unit refuses, and
// false for any other error. The text names the attachment or the profile, and
// never a value.
func Classify(err error) (problem.Problem, bool) {
	if errors.Is(err, job.ErrSecretsWithheld) {
		return problem.Refused(err, http.StatusConflict, errcode.JobSecretsWithheld), true
	}

	for _, r := range profileRefusals() {
		if errors.Is(err, r.err) {
			return problem.Refused(err, r.status, r.code), true
		}
	}

	return problem.Pass()
}

// Reason returns the reason for the audit entry of a start that a
// profile of the unit refuses, and false for any other error.
func Reason(err error) (string, bool) {
	if errors.Is(err, job.ErrSecretsWithheld) {
		return reasonWithheld, true
	}

	if _, refused := Classify(err); refused {
		return reasonProfile, true
	}

	return "", false
}

// GateReason returns the reason for the audit entry of a start that an enforced
// gate refuses, with the IDs of the gates when err names them, and false for any
// other error. A gate that the server cannot read has no ID.
func GateReason(err error) (string, bool) {
	if gates, ok := errors.AsType[*job.GateError](err); ok {
		ids := make([]string, 0, len(gates.Gates))
		for _, g := range gates.Gates {
			ids = append(ids, g.ID)
		}

		return reasonGate + ": " + strings.Join(ids, ", "), true
	}

	if errors.Is(err, job.ErrGateEnforced) {
		return reasonGate, true
	}

	return "", false
}

// KeepDenied answers the refusal of the authority of an attachment, and false
// for any other error. This refusal wraps a denial. The authority is not the
// caller, so the standard answer would send the caller to ask for an action that
// does not help.
func KeepDenied(err error) (problem.Problem, bool) {
	if errors.Is(err, profile.ErrAttachmentAuthority) {
		return Classify(err)
	}

	return problem.Pass()
}
