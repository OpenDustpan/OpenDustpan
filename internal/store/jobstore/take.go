package jobstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/wholeclaim"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// toolOpenTofu is the tool whose units are workspaces. A stack has no claim.
const toolOpenTofu = "opentofu"

// takePhase binds the event of req to its durable claim, and then claims the
// workspace of the job of t for a phase that applies.
func takePhase(ctx context.Context, tx Tx, cur *job.Job, t transition, req applyRequest) error {
	if err := bindClaim(ctx, tx, cur, req.change); err != nil {
		return err
	}

	return takeWorkspace(ctx, tx, t, req)
}

// takeWorkspace makes the claim of the whole workspace of the job of t when the event of
// req gives an executor a phase that applies. It runs in the transaction of that
// event, so an executor never holds the phase without the claim, and a refused
// claim changes nothing. Every value comes from the stored job.
//
// It returns a job.UnitHeldError for a workspace that another holder claims or
// locks, job.ErrPlanStale when the state is not the state that the plan read,
// job.ErrStateEncryptionUnknown when the state needs an encryption check,
// and job.ErrUnitGone for a workspace that is gone.
//
// Defense in depth: the dispatch checks the plan too. A state version can commit
// after the dispatch, so this check does not rely on it.
func takeWorkspace(ctx context.Context, tx Tx, t transition, req applyRequest) error {
	next := t.next
	if req.change.Event != job.EventClaim || next.Spec.Unit.Tool() != toolOpenTofu ||
		next.Phases[next.Current].Kind != job.PhaseApply {
		return nil
	}

	if err := checkPlans(ctx, tx, next, time.Time{}); err != nil {
		return err
	}

	err := tx.WithUnitClaims(ctx, req.fence, next.Spec.Unit.UnitID(), func(claims workspace.ClaimTx) error {
		ask, err := wholeClaimOf(ctx, claims, t)
		if err != nil {
			return err
		}

		_, err = wholeclaim.Take(ctx, claims, ask)

		return err
	})

	return takeError(err)
}

// wholeClaimOf returns the claim that the phase of the job of t needs: the plan of the plan
// phase before it and the state version that this plan read. A phase with no
// plan phase before it, such as a refresh, starts from the current version.
func wholeClaimOf(ctx context.Context, tx workspace.ClaimTx, t transition) (wholeclaim.Request, error) {
	j := t.next
	req := wholeclaim.Request{JobID: string(j.ID), PlanID: "", Base: "", NoState: false, At: t.at}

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
		current, _, err := tx.CurrentVersion(ctx)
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
	if held, ok := errors.AsType[*wholeclaim.HeldError](err); ok {
		return &job.UnitHeldError{Claim: held.Claim, Job: job.ID(held.Job), Holder: held.Holder}
	}

	if locked, ok := errors.AsType[*wholeclaim.LockedError](err); ok {
		return &job.UnitHeldError{Claim: "", Job: "", Holder: locked.Holder}
	}

	switch {
	case errors.Is(err, workspace.ErrClaimTouchedBase):
		return fmt.Errorf("%w: %w", job.ErrPlanStale, err)
	case errors.Is(err, wholeclaim.ErrEncryptionUnknown):
		return fmt.Errorf("%w: %w", job.ErrStateEncryptionUnknown, err)
	case errors.Is(err, workspace.ErrNotFound):
		return fmt.Errorf("%w: %w", job.ErrUnitGone, err)
	default:
		return err
	}
}
