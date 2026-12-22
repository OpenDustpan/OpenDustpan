package jobstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// toolOpenTofu is the tool whose units are workspaces. A stack has no claim.
const toolOpenTofu = "opentofu"

// takeWorkspace makes the claim of the whole workspace of next when the event ev
// gives an executor a phase that applies. It runs in the transaction of that
// event, so an executor never holds the phase without the claim, and a refused
// claim changes nothing. Every value comes from the stored job.
//
// It returns a job.UnitHeldError for a workspace that another holder claims or
// locks, job.ErrPlanStale when the state is not the state that the plan read,
// and job.ErrUnitGone for a workspace that is gone.
//
// Defense in depth: the dispatch checks the plan too. A state version can commit
// after the dispatch, so this check does not rely on it.
func takeWorkspace(
	ctx context.Context, tx Tx, next *job.Job, ev job.Event, fence namespace.Fence, now time.Time,
) error {
	if ev != job.EventClaim || next.Spec.Unit.Tool() != toolOpenTofu ||
		next.Phases[next.Current].Kind != job.PhaseApply {
		return nil
	}

	if err := checkPlans(ctx, tx, next, time.Time{}); err != nil {
		return err
	}

	claims, err := tx.UnitClaims(ctx, fence, next.Spec.Unit.UnitID())
	if err != nil {
		return takeError(err)
	}

	req, err := wholeClaimOf(ctx, claims, next, now)
	if err != nil {
		return takeError(err)
	}

	_, err = workspace.TakeWholeWorkspace(ctx, claims, req)

	return takeError(err)
}

// wholeClaimOf returns the claim that the phase of j needs: the plan of the plan
// phase before it and the state version that this plan read. A phase with no
// plan phase before it, such as a refresh, starts from the current version.
func wholeClaimOf(ctx context.Context, tx workspace.ClaimTx, j *job.Job, now time.Time) (workspace.WholeClaim, error) {
	req := workspace.WholeClaim{JobID: string(j.ID), PlanID: "", Base: "", NoState: false, At: now}

	if j.Current > 0 && j.Phases[j.Current-1].Kind == job.PhasePlan {
		plan := j.Phases[j.Current-1].Plan

		// Defense in depth: checkPlans refuses a phase with no plan too. This check
		// does not rely on it; it stays so that no apply holds a claim that names
		// no plan.
		if plan == nil || plan.ID == "" {
			return req, fmt.Errorf("%w: %w", job.ErrPlanStale, job.ErrNoPlan)
		}

		req.PlanID, req.Base = plan.ID, workspace.StateVersionID(plan.StateVersion)
	} else {
		current, err := tx.CurrentVersion(ctx)
		if err != nil {
			return req, fmt.Errorf("read the current state version: %w", err)
		}

		req.Base = current
	}

	req.NoState = req.Base == ""

	return req, nil
}

// takeError returns the job error of a refused claim of a workspace, and every
// other error as it is.
func takeError(err error) error {
	if held, ok := errors.AsType[*workspace.WholeHeldError](err); ok {
		return &job.UnitHeldError{Claim: held.Claim, Job: job.ID(held.Job), Holder: held.Holder}
	}

	if locked, ok := errors.AsType[*workspace.WorkspaceLockedError](err); ok {
		return &job.UnitHeldError{Claim: "", Job: "", Holder: locked.Holder}
	}

	switch {
	case errors.Is(err, workspace.ErrClaimTouchedBase):
		return fmt.Errorf("%w: %w", job.ErrPlanStale, err)
	case errors.Is(err, workspace.ErrNotFound):
		return fmt.Errorf("%w: %w", job.ErrUnitGone, err)
	default:
		return err
	}
}
