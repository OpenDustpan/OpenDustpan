package jobs

import (
	"errors"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/profile"
)

// Reasons of the audit entries of a start that a profile of the unit refuses.
const (
	reasonWithheld = "the code is not a protected branch of the unit, and a profile covers the unit"
	reasonProfile  = "a job cannot open a profile of the unit"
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

// classifyProfiles answers a start that a profile of the unit refuses, and
// false for any other error. The text names the attachment or the profile, and
// never a value.
func classifyProfiles(err error) (problem.Problem, bool) {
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

// profileReason returns the reason for the audit entry of a start that a
// profile of the unit refuses, and false for any other error.
func profileReason(err error) (string, bool) {
	if errors.Is(err, job.ErrSecretsWithheld) {
		return reasonWithheld, true
	}

	if _, refused := classifyProfiles(err); refused {
		return reasonProfile, true
	}

	return "", false
}
