package problem

import (
	"errors"
	"net/http"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/job"
)

// UnitRefusal returns the answer to a start of a job that the job store refused
// because of the unit, and false for each other error. Each text is fixed.
//
// Defense in depth: the text of err can hold the text of a driver error, a
// namespace name or a unit ID. The answer does not rely on the store to keep
// them out of its error.
func UnitRefusal(err error) (Problem, bool) {
	var none Problem

	if !errors.Is(err, job.ErrUnitOutsideFence) {
		return none, false
	}

	// A failed read of the unit matches the refusal of a missing unit too. The
	// start stays refused, and a second try can pass. The store logs the cause.
	if errors.Is(err, job.ErrCheckUnavailable) {
		return RefusedText("the server could not read the unit: send the request again",
			http.StatusServiceUnavailable, errcode.JobCheckUnavailable), true
	}

	return RefusedText("the unit is not a live unit of this namespace",
		http.StatusBadRequest, errcode.JobInvalid), true
}
