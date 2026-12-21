// Package claimplan reads the stored plan of a runner job for its apply claim.
package claimplan

import (
	"context"
	"errors"
	"fmt"
	"io"

	"opendustpan.org/opendustpan/internal/tofuplan"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// toolOpenTofu is the tool of the units that this package reads.
const toolOpenTofu = "opentofu"

// ErrMissingDependency reports a New call without a required port.
var ErrMissingDependency = errors.New("claimplan: a required dependency is missing")

// Jobs reads one job.
type Jobs interface {
	// Get returns the job with the ID id, or an error that matches
	// job.ErrNotFound.
	Get(ctx context.Context, id job.ID) (job.Job, error)
}

// Parts opens the parts of a stored plan. job.ArtifactReader implements it.
type Parts interface {
	// OpenPlanPart returns the plaintext of the part k of the plan, as
	// job.ArtifactReader does.
	OpenPlanPart(ctx context.Context, ns namespace.Name, plan string, k job.OutputKind) (io.ReadCloser, error)
}

// Reader is the adapter of workspace.ClaimPlans over the job store and the
// stored plans.
type Reader struct {
	jobs  Jobs
	parts Parts
}

var _ workspace.ClaimPlans = (*Reader)(nil)

// New returns a Reader. Both ports are required.
func New(jobs Jobs, parts Parts) (*Reader, error) {
	switch {
	case jobs == nil:
		return nil, fmt.Errorf("%w: jobs", ErrMissingDependency)
	case parts == nil:
		return nil, fmt.Errorf("%w: plan parts", ErrMissingDependency)
	}

	return &Reader{jobs: jobs, parts: parts}, nil
}

// ReadsDataSource implements workspace.ClaimPlans. It reads the readable part
// of the plan on the server, and no value of the plan enters an error.
func (r *Reader) ReadsDataSource(
	ctx context.Context, ns namespace.Name, ws workspace.ID, jobID string,
) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, fmt.Errorf("read the plan of job %s: %w", jobID, err)
	}

	plan, err := r.newestPlan(ctx, ns, ws, jobID)
	if err != nil {
		return false, unproven(ctx, err)
	}

	rc, err := r.parts.OpenPlanPart(ctx, ns, plan, job.OutputPlanDisplay)
	if err != nil {
		return false, unproven(ctx, fmt.Errorf("open plan %s: %w", plan, err))
	}

	found, err := tofuplan.ReadsDataSource(rc, tofuplan.MaxPlanBytes)

	// The reader checks the hash of the part at its end, so an error of the
	// close also leaves the plan unproven.
	if err = errors.Join(err, rc.Close()); err != nil {
		return false, unproven(ctx, fmt.Errorf("read plan %s: %w", plan, err))
	}

	return found, nil
}

// newestPlan returns the ID of the plan of the newest plan phase that the job
// reached. A newest plan phase with no plan is an error: an older plan is not
// the plan that the job applies.
func (r *Reader) newestPlan(ctx context.Context, ns namespace.Name, ws workspace.ID, jobID string) (string, error) {
	if jobID == "" || ws == "" {
		return "", fmt.Errorf("%w: the claim names no job or no workspace", workspace.ErrClaimPlanUnproven)
	}

	j, err := r.jobs.Get(ctx, job.ID(jobID))
	if err != nil {
		return "", fmt.Errorf("read job %s: %w", jobID, err)
	}

	// Defense in depth: the route binds a job token to its job and its
	// workspace. This check does not rely on the route; it stays so that a new
	// caller never proves a claim with the plan of another workspace.
	unit := j.Spec.Unit
	if j.ID != job.ID(jobID) || unit.Tool() != toolOpenTofu || unit.Namespace() != ns || unit.UnitID() != string(ws) {
		return "", fmt.Errorf("%w: job %s is not a job of workspace %s", workspace.ErrClaimPlanUnproven, jobID, ws)
	}

	for i := min(j.Current, len(j.Phases)-1); i >= 0; i-- {
		phase := &j.Phases[i]
		if phase.Kind != job.PhasePlan {
			continue
		}

		if phase.Plan == nil || phase.Plan.ID == "" {
			return "", fmt.Errorf(
				"%w: the newest plan phase of job %s stored no plan", workspace.ErrClaimPlanUnproven, jobID,
			)
		}

		return phase.Plan.ID, nil
	}

	return "", fmt.Errorf("%w: job %s has no plan phase", workspace.ErrClaimPlanUnproven, jobID)
}

// unproven returns err as an error that matches workspace.ErrClaimPlanUnproven,
// or as the end of ctx when ctx ended.
func unproven(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("%w: %w", ctxErr, err)
	}

	if errors.Is(err, workspace.ErrClaimPlanUnproven) {
		return err
	}

	return fmt.Errorf("%w: %w", workspace.ErrClaimPlanUnproven, err)
}
