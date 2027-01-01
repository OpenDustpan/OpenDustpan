package refusal

import (
	"errors"
	"net/http"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/profile"
)

// Reasons of the audit entries of a start that a profile of the unit refuses.
const (
	reasonWithheld = "the code is not a protected branch of the repository of the unit, and a profile covers the unit"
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
		// An unfinished import wraps ErrReference too. The caller can retry.
		{profile.ErrUnfinished, errcode.ProfileUnfinished, http.StatusServiceUnavailable},
		{profile.ErrReference, errcode.ProfileReference, http.StatusUnprocessableEntity},
		{profile.ErrLimit, errcode.ProfileLimit, http.StatusUnprocessableEntity},
		{profile.ErrNotFound, errcode.ProfileNotFound, http.StatusNotFound},
		{profile.ErrInvalid, errcode.ProfileInvalid, http.StatusBadRequest},
	}
}

// ProfileStart answers a start that a profile of the unit refuses, and
// false for any other error. The text names the attachment or the profile, and
// never a value.
func ProfileStart(err error) (int, string, bool) {
	if errors.Is(err, job.ErrSecretsWithheld) {
		return http.StatusConflict, errcode.JobSecretsWithheld, true
	}

	for _, r := range profileRefusals() {
		if errors.Is(err, r.err) {
			return r.status, r.code, true
		}
	}

	return 0, "", false
}

// profileStartReason returns the reason for the audit entry of a start that a
// profile of the unit refuses, and false for any other error.
func profileStartReason(err error) (string, bool) {
	if errors.Is(err, profile.ErrUnfinished) {
		return "", false
	}

	if errors.Is(err, job.ErrSecretsWithheld) {
		return reasonWithheld, true
	}

	if _, _, refused := ProfileStart(err); refused {
		return reasonProfile, true
	}

	return "", false
}
