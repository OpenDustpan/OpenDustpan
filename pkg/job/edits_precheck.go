package job

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
)

// planOf returns the spec of a start, with the facts that only the server gives.
func (s *service) planOf(ctx context.Context, unit identity.Object, req *StartRequest) (Spec, error) {
	var none Spec

	if err := s.checkEditsBeforePlan(ctx, unit, req); err != nil {
		return none, err
	}

	spec, err := s.planner.Plan(ctx, unit, req)
	if err != nil {
		return none, fmt.Errorf("plan job: %w", err)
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
// before the planner calls the Git host. The caller holds the start action of a
// write-back, so the answer can name the gate. StartOnce checks the gates of
// each start again after the plan, and does not rely on this check.
func (s *service) checkEditsBeforePlan(ctx context.Context, unit identity.Object, req *StartRequest) error {
	if len(req.Edits) == 0 {
		return nil
	}

	if err := s.checkGates(ctx, unit); err != nil {
		return &StartRefusalError{Action: ActionUnitWriteBack, Object: unit, Err: err}
	}

	return nil
}
