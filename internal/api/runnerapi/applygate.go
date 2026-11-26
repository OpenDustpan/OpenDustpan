package runnerapi

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// ApplyClaimGate is the job.ApplyClaimGate over the claim registry. For a job
// of the OpenTofu tool it checks the accepted claim of its workspace; for a
// job of the Pulumi tool it needs no claim; any other tool is denied.
type ApplyClaimGate struct {
	jobs   JobReader
	claims *workspace.ClaimRegistry
}

var _ job.ApplyClaimGate = (*ApplyClaimGate)(nil)

// NewApplyClaimGate returns the gate over jobs and claims. A nil registry
// denies every OpenTofu apply, so a server with no registry fails closed.
func NewApplyClaimGate(jobs JobReader, claims *workspace.ClaimRegistry) *ApplyClaimGate {
	return &ApplyClaimGate{jobs: jobs, claims: claims}
}

// ApplyClaimHeld implements job.ApplyClaimGate.
func (g *ApplyClaimGate) ApplyClaimHeld(ctx context.Context, c job.PhaseClaim) error {
	j, err := g.jobs.Get(ctx, c.Job)
	if err != nil {
		return fmt.Errorf("read job %s: %w", c.Job, err)
	}

	switch tool := j.Spec.Unit.Tool(); tool {
	case "opentofu":
		if g.claims == nil {
			return fmt.Errorf("%w: this server has no claim registry", job.ErrApplyClaimRequired)
		}

		if err := g.claims.ApplyClaim(ctx, workspace.ID(j.Spec.Unit.UnitID()), string(j.ID)); err != nil {
			if errors.Is(err, workspace.ErrClaimRequired) || errors.Is(err, workspace.ErrClaimOverlap) {
				return fmt.Errorf("%w: %w", job.ErrApplyClaimRequired, err)
			}

			return err
		}

		return nil
	case "pulumi":
		return nil
	default:
		return fmt.Errorf("%w: the tool %q has no apply claim rule", job.ErrApplyClaimRequired, tool)
	}
}
