package jobs

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// damagedError is errDamaged for a caller who may read the unit of the job. It
// names the unit and the state of the row, so that a client can find what the
// caller may do with the job. Its text is the text of errDamaged: it holds
// neither value.
type damagedError struct{ about problem.AboutUnit }

// Error returns the fixed text of errDamaged.
func (*damagedError) Error() string { return errDamaged.Error() }

// Unwrap returns errDamaged.
func (*damagedError) Unwrap() error { return errDamaged }

// damagedRefusal returns the answer of the wrapper to a request of p for the
// damaged job of t. The unit is the one that the resolver found in the
// inventory from the unit ID column of the row, or that ID alone when the unit is
// deleted, and the state is the state column. Neither comes from the body of the row, which did not decode.
func (h *Handler) damagedRefusal(ctx context.Context, p identity.Principal, t *target) error {
	// Defense in depth: the wrapper checks the reads of the route before it
	// calls this function. This check stays so that a route that does not list
	// job:read never names the unit. It does not rely on the route table.
	err := h.authz.Authorize(ctx, p, identity.ActionJobRead, t.obj)
	if errors.Is(err, identity.ErrDenied) {
		return errNotFound
	}

	if err != nil {
		return fmt.Errorf("authorize the read of a damaged job: %w", err)
	}

	// For a deleted unit the object is the namespace, so the check above asked for
	// job:read on the whole namespace. The list of the jobs names the ID to the same callers.
	unit := toUnitResponse(t.obj, t.deletedUnit)

	return &damagedError{about: problem.AboutUnit{
		Unit:  problem.Unit{ID: unit.ID, Tool: unit.Tool, Name: unit.Name},
		State: knownState(t.damagedState), Deleted: unit.Deleted,
	}}
}

// knownState returns s when it is a state of a job, and "" for any other value.
// The column of a damaged row can hold a value that this version does not know.
func knownState(s job.State) string {
	if !slices.Contains(job.States(), s) {
		return ""
	}

	return string(s)
}

// withDamagedUnit returns out, the 409 for a damaged job, with the unit and the
// state that err holds. The refusal of a handler holds neither.
func withDamagedUnit(out problem.Problem, err error) problem.Problem {
	if damaged, ok := errors.AsType[*damagedError](err); ok && damaged != nil {
		out.About = &damaged.about
	}

	return out
}
