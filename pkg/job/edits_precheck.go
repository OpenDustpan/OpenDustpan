package job

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
)

// planOf returns the spec of a start, with the facts that only the server gives.
// f is nil for a start that a caller made.
func (s *service) planOf(
	ctx context.Context, a Actor, unit identity.Object, req *StartRequest, f *followsAdmission,
) (Spec, error) {
	var none Spec

	if err := s.checkEditsBeforePlan(ctx, a, unit, req); err != nil {
		return none, err
	}

	// Keep the bound request separate from the mutable planner input.
	planReq := req
	if f != nil {
		_, copyReq := f.plan()
		planReq = &copyReq
	}

	spec, err := s.planner.Plan(ctx, unit, planReq)
	if err != nil {
		return none, fmt.Errorf("plan job: %w", err)
	}

	if f != nil && spec.Executor != ExecutorRunner {
		return none, identity.ErrDenied
	}

	if err := checkPlanned(unit, &spec, req); err != nil {
		return none, err
	}

	if err := fixServerFacts(ctx, s.refProtected, unit, req, &spec); err != nil {
		return none, err
	}

	return spec, nil
}

// checkEditsBeforePlan refuses a start with edits that an enforced gate covers,
// before the planner calls the Git host. It first asks for the start action of a
// write-back, because preAuthorize accepts any start action for a request with no
// executor. So the answer can name the gate. startPlan checks the gates of
// each start again after the plan, and does not rely on this check.
func (s *service) checkEditsBeforePlan(ctx context.Context, a Actor, unit identity.Object, req *StartRequest) error {
	if len(req.Edits) == 0 {
		return nil
	}

	err := s.authorizeAll(ctx, a, []Requirement{{Action: ActionUnitWriteBack, Object: unit}})
	if err != nil {
		return err
	}

	var spec Spec

	spec.Unit, spec.Operation, spec.Executor = unit, req.Operation, ExecutorWriteBack

	if err := s.checkGates(ctx, unit, &spec); err != nil {
		return &StartRefusalError{Action: ActionUnitWriteBack, Object: unit, Err: err}
	}

	return nil
}
