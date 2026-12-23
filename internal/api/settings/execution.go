package settings

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/execution"
	"opendustpan.org/opendustpan/internal/unitsettingssvc"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// revisionNewest is the origin of the revision of a profile source: each start reads the
// newest revision.
const revisionNewest = "newest-revision"

// executionBlockBody is the content of an execution block. Commands has the steps of each
// operation that the block names, and TimeoutsSeconds the time limit of each phase.
type executionBlockBody struct {
	Image           string                `json:"image"`
	Commands        map[string][]stepBody `json:"commands"`
	TimeoutsSeconds map[string]int64      `json:"timeoutsSeconds"`
}

// executionRefusalBody is the refusal that a start of the unit would get now.
type executionRefusalBody struct {
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

// executionResponse is what a start of the unit would use now.
type executionResponse struct {
	// Source is default or profile.
	Source string `json:"source"`
	// Profile is the ID of the profile, or empty.
	Profile string `json:"profile"`
	// Revision is the revision that a start would fix in its job, or 0.
	Revision int `json:"revision"`
	// RevisionOrigin is newest-revision for a profile, or empty.
	RevisionOrigin string `json:"revisionOrigin"`
	// Digest is the SHA-256 digest of the block, or empty.
	Digest string `json:"digest"`
	// Refusal is null when a start can use the source.
	Refusal *executionRefusalBody `json:"refusal"`
	// Block is null when the source has none, when the server could not read it, and when
	// BlockWithheld is true.
	Block *executionBlockBody `json:"block"`
	// BlockWithheld is true when the caller does not have profile:read on the profile.
	BlockWithheld bool `json:"blockWithheld"`
}

// getExecution answers GET .../units/{unit_id}/settings/execution with the source that a
// start of the unit would use now, and the refusal that the start would get.
func (h *Handler) getExecution(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	ctx := r.Context()

	src, err := h.execution.Read(ctx, t.obj)

	refused, isRefusal := errors.AsType[*job.ExecutionRefusedError](err)
	if err != nil && !isRefusal {
		h.writeError(ctx, w, err)

		return
	}

	out := executionResponse{
		Source: string(src.Source), Profile: src.Profile, Revision: src.Revision, RevisionOrigin: "",
		Digest: src.Digest, Refusal: nil, Block: nil, BlockWithheld: false,
	}

	if src.Revision > 0 {
		out.RevisionOrigin = revisionNewest
	}

	if isRefusal {
		out.Refusal = &executionRefusalBody{Reason: string(refused.Reason), Message: refused.Detail}
	}

	if src.Digest != "" {
		canRead, readErr := h.canReadProfile(r, p, t, &src)
		if readErr != nil {
			h.writeError(ctx, w, readErr)

			return
		}

		out.BlockWithheld = !canRead
		if canRead {
			out.Block = blockBody(&src.Block)
		}
	}

	h.writeJSON(ctx, w, out)
}

// canReadProfile tells if p has profile:read on the profile of src. A caller without it
// gets the rest of the answer, so this is no refusal and has no audit entry.
func (h *Handler) canReadProfile(
	r *http.Request, p identity.Principal, t *target, src *unitsettingssvc.Source,
) (bool, error) {
	obj, err := identity.ProfileObject(t.ns.Name, src.Profile)
	if err != nil {
		return false, fmt.Errorf("profile of the execution settings: %w", err)
	}

	err = h.guard.Decide(r.Context(), p, identity.ActionProfileRead, obj)

	switch {
	case errors.Is(err, identity.ErrDenied):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("authorize %s: %w", identity.ActionProfileRead, err)
	}

	return true, nil
}

func blockBody(b *execution.Block) *executionBlockBody {
	out := &executionBlockBody{
		Image: b.Image(), Commands: map[string][]stepBody{}, TimeoutsSeconds: map[string]int64{},
	}

	for _, op := range []job.Operation{
		job.OperationPlan, job.OperationApply, job.OperationRefresh, job.OperationDestroy,
	} {
		if steps, ok := b.Commands(op); ok {
			out.Commands[string(op)] = stepBodies(steps)
		}
	}

	for _, phase := range []job.PhaseKind{job.PhasePlan, job.PhaseApply} {
		if d, ok := b.Timeout(phase); ok {
			out.TimeoutsSeconds[string(phase)] = int64(d / time.Second)
		}
	}

	return out
}
