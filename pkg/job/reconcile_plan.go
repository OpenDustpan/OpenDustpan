package job

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// reasonPlanDenied starts the reason of a job that failed because a gate denied
// its plan. The ID of the decision record follows it.
const reasonPlanDenied = "a gate denied the plan of the job: decision record "

// errNoPlanGates reports a reconciler or a job store that cannot decide a plan.
var errNoPlanGates = errors.New("this server evaluates no gates for a stored plan")

// decidePlan makes sure that the gates decided the stored plan before the
// apply phase of the queued job j waits for approvals or dispatches. It reports
// whether j may go on. A deny ends the job. Without a decision the job stays
// queued with the wait reason WaitPlanGates. After a write it reads j again, so
// the caller goes on with the stored version.
//
// A phase whose plan phase stored no plan goes on: the dispatch ends such a job
// with ReasonNoPlan.
func (run *reconcileRun) decidePlan(ctx context.Context, j *Job) (bool, error) {
	if !NeedsPlanDecision(j) || j.Phases[j.Current-1].Plan == nil {
		return true, nil
	}

	err := CheckPlanDecision(j)
	if errors.Is(err, ErrPlanUndecided) {
		stored, askErr := run.askPlanGates(ctx, j)
		if !stored || askErr != nil {
			return false, askErr
		}

		err = CheckPlanDecision(j)
	}

	switch {
	case err == nil:
		return j.State == StateQueued, nil
	case errors.Is(err, ErrPlanDenied):
		return false, run.failQueued(ctx, j, reasonPlanDenied+string(j.Phases[j.Current].Decision.Record))
	default:
		return false, run.holdPlan(ctx, j, err)
	}
}

// askPlanGates asks the gates for the decision of the plan of j, stores it and
// reads j again. It reports whether the decision is stored.
func (run *reconcileRun) askPlanGates(ctx context.Context, j *Job) (bool, error) {
	store, ok := run.r.cfg.Store.(planDecisionStore)
	if !ok || run.r.cfg.DecidePlan == nil {
		return false, run.holdPlan(ctx, j, errNoPlanGates)
	}

	// The evaluation writes a decision record, so the principal of the
	// reconcile needs its action before the gates run.
	allowed, err := run.allowed(ctx, j)
	if err != nil || !allowed {
		return false, err
	}

	fence, err := run.fence(ctx, j.Spec.Unit.Namespace())
	if err != nil {
		run.skip(j, err)

		return false, nil
	}

	d, err := run.r.cfg.DecidePlan(ctx, j, fence)

	switch {
	case errors.Is(err, ErrUnitGone):
		return false, run.failQueued(ctx, j, ReasonUnitGone)
	case err != nil:
		return false, run.holdPlan(ctx, j, err)
	}

	// Defense in depth: the store checks the decision against the locked row.
	// This check stays so that a decision for another plan shows as a wait of
	// the job. It does not rely on the store.
	if err := QueuedPlanDecision(j, &d); err != nil {
		return false, run.holdPlan(ctx, j, err)
	}

	return run.storePlanDecision(ctx, store, j, &d, fence)
}

// storePlanDecision stores d with its audit entry and reads j again.
func (run *reconcileRun) storePlanDecision(
	ctx context.Context, store planDecisionStore, j *Job, d *PlanDecision, fence namespace.Fence,
) (bool, error) {
	e := run.entry(j, identity.ActionJobReconcile,
		fmt.Sprintf("the gates decided the plan: %s, decision record %s", d.Result, d.Record))
	if d.Result == gate.ResultDeny {
		e.Outcome = audit.OutcomeDenied
	}

	if err := store.DecidePlan(ctx, j, *d, fence, e); err != nil {
		var c Change

		c.Event = EventNeedApproval
		_, err = run.afterApply(ctx, j, &c, err)

		return false, err
	}

	fresh, err := run.r.cfg.Store.Get(ctx, j.ID)
	if err != nil {
		run.skip(j, err)

		return false, nil
	}

	*j = fresh

	return true, nil
}

// holdPlan keeps the queued job j because nothing decided its plan. The cause
// goes to the log only: it can hold more text than an audit reason allows.
func (run *reconcileRun) holdPlan(ctx context.Context, j *Job, cause error) error {
	run.res.Waiting++
	run.r.cfg.Log.WarnContext(ctx, "job reconcile has no gate decision for a stored plan",
		slog.String("job", string(j.ID)), slog.String("error", cause.Error()))

	fence, err := run.fence(ctx, j.Spec.Unit.Namespace())
	if err != nil {
		run.skip(j, err)

		return nil
	}

	e := run.entry(j, identity.ActionJobReconcile, "the gates did not decide the stored plan")
	e.Outcome = audit.OutcomeDenied

	// The job document shows the wait. A job that already shows it gets the
	// entry only.
	if store, ok := run.r.cfg.Store.(planDecisionStore); ok && j.Wait != WaitPlanGates {
		err = store.HoldPlan(ctx, j, fence, e)
		if err == nil {
			return nil
		}

		run.r.cfg.Log.WarnContext(ctx, "job reconcile could not show the wait for the plan gates",
			slog.String("job", string(j.ID)), slog.String("error", err.Error()))
	}

	if err := run.r.denier.DenyStart(ctx, fence, e); err != nil {
		return fmt.Errorf("record the refusal of an undecided plan: %w", err)
	}

	return nil
}
