package job

import (
	"context"

	"opendustpan.org/opendustpan/pkg/identity"
)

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
