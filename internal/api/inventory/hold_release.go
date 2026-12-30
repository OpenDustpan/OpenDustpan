package inventory

import (
	"encoding/json"
	"fmt"
	"net/http"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/textbody"
	"opendustpan.org/opendustpan/pkg/job"
)

// Bound the whole document below the inventory middleware limit. Every job
// of the unit must fit in one request. Never truncate the set to a page.
const maxHoldReleaseBodyBytes = 512 << 10

// DecodeHoldRelease reads one request to release the change holds of a unit.
// A refusal wraps changehold.ErrInvalidRelease. Read errors, including
// textbody.ErrTooLarge, remain available to the HTTP adapter.
func DecodeHoldRelease(w http.ResponseWriter, r *http.Request) (changehold.ReleaseRequest, error) {
	// A struct decode folds case and lets "Jobs" replace "jobs". Check
	// exact keys after textbody has rejected repeated names and bad text.
	var fields map[string]json.RawMessage
	var zero changehold.ReleaseRequest
	if err := textbody.Decode(w, r, maxHoldReleaseBodyBytes, &fields, textbody.Object()); err != nil {
		return zero, fmt.Errorf("%w: %w", changehold.ErrInvalidRelease, err)
	}

	var req changehold.ReleaseRequest
	if len(fields) != 2 || textbody.Unmarshal(fields["jobs"], &req.Jobs) != nil ||
		textbody.Unmarshal(fields["reason"], &req.Reason) != nil {
		return zero, fmt.Errorf("%w: send only jobs as a list of IDs and reason as text", changehold.ErrInvalidRelease)
	}
	for _, id := range req.Jobs {
		if !job.ValidID(job.ID(id)) {
			return zero, fmt.Errorf("%w: invalid job ID", changehold.ErrInvalidRelease)
		}
	}
	if err := req.Validate(); err != nil {
		return zero, err
	}

	return req, nil
}
