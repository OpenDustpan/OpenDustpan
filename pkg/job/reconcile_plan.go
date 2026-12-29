package job

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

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
	if errors.Is(err, ErrPlanUndecided) || run.askAgain(j) {
		stored, askErr := run.askPlanGates(ctx, j)
		if !stored || askErr != nil {
			return false, askErr
		}

		err = CheckPlanDecision(j)
	}

	if err == nil {
		err = checkPlanStart(j, run.r.cfg.Approvers)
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

// maxPlanRetryAhead is far more than the difference of the clocks of the store and
// of the server, which must not cause an evaluation at each run.
const maxPlanRetryAhead = 24 * time.Hour

// askAgain reports whether the gates get the plan of j again: their last
// evaluation ended in an error, and the time of the next one is there. A warn and
// open approvals keep their first decision: a person answers it. The producer of the
// plan facts tries a storage fault again before the decision. A time a day ahead, for
// example of a restored row, does not hold the job.
func (run *reconcileRun) askAgain(j *Job) bool {
	d := j.Phases[j.Current].Decision

	if d == nil {
		return false
	}

	next, again := d.NextEvaluation()

	return again && (!run.now.Before(next) || next.Sub(run.now) > maxPlanRetryAhead)
}

// askPlanGates asks the gates for the decision of the plan of j, stores it and
// reads j again. It reports whether the decision is stored.
func (run *reconcileRun) askPlanGates(ctx context.Context, j *Job) (bool, error) {
	// The evaluation writes a decision record and a hold changes the job, so the
	// principal of the reconcile needs its action before both.
	allowed, err := run.allowed(ctx, j)
	if err != nil || !allowed {
		return false, err
	}

	store, ok := run.r.cfg.Store.(planDecisionStore)
	if !ok || run.r.cfg.DecidePlan == nil {
		return false, run.holdPlan(ctx, j, errNoPlanGates)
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
	if d.Result != gate.ResultAllow {
		e.Outcome = audit.OutcomeDenied
	}

	if err := store.DecidePlan(ctx, j, *d, fence, e); err != nil {
		return false, run.afterPlanWrite(ctx, j, err)
	}

	fresh, err := run.r.cfg.Store.Get(ctx, j.ID)
	if err != nil {
		run.skip(j, err)

		return false, nil
	}

	*j = fresh

	return true, nil
}

// afterPlanWrite handles the error of a write of the plan decision or of its
// wait as the error of a dispatch: a stale plan plans again, and a job whose
// unit is gone ends.
func (run *reconcileRun) afterPlanWrite(ctx context.Context, j *Job, err error) error {
	var c Change

	c.Event = EventDispatch
	_, err = run.afterApply(ctx, j, &c, err)

	return err
}

// holdPlan keeps the queued job j because nothing decided its plan. The cause
// goes to the log only: it can hold more text than an audit reason allows. The
// store writes one entry for each wait and not one for each run.
func (run *reconcileRun) holdPlan(ctx context.Context, j *Job, cause error) error {
	run.r.cfg.Log.WarnContext(ctx, "job reconcile has no gate decision for a stored plan",
		slog.String("job", string(j.ID)), slog.String("error", cause.Error()))

	fence, err := run.fence(ctx, j.Spec.Unit.Namespace())
	if err != nil {
		run.skip(j, err)

		return nil
	}

	holder, why := undecidedPlan(cause)
	e := run.entry(j, identity.ActionJobReconcile, why)
	e.Outcome = audit.OutcomeDenied

	store, ok := run.r.cfg.Store.(planDecisionStore)
	if !ok {
		run.res.Waiting++

		return run.denyPlan(ctx, fence, &e)
	}

	err = store.HoldPlan(ctx, j, holder, fence, e)
	if err == nil {
		run.res.Waiting++

		return nil
	}

	failed := run.res.Failed

	err = run.afterPlanWrite(ctx, j, err)
	if err != nil || run.res.Failed == failed {
		return err
	}

	// The job cannot show the wait, so the refusal gets its entry alone.
	return run.denyPlan(ctx, fence, &e)
}

// undecidedPlan returns the holder and the audit reason for the cause of a hold.
// Each text is fixed, or holds the result and the record ID of a valid decision only.
func undecidedPlan(cause error) (PlanHolder, string) {
	switch {
	case errors.Is(cause, ErrPlanHeld):
		return PlanHolderNone, cause.Error()
	case errors.Is(cause, ErrPlanStarter):
		return PlanHolderStarter, "the gates did not get the stored plan: " + ErrPlanStarter.Error()
	case errors.Is(cause, ErrPlanCredential):
		return PlanHolderCredential, "the gates did not get the stored plan: " + ErrPlanCredential.Error()
	default:
		return PlanHolderNone, "the gates did not decide the stored plan"
	}
}

// denyPlan writes the denied entry e of a plan that nothing decided.
func (run *reconcileRun) denyPlan(ctx context.Context, fence namespace.Fence, e *audit.Entry) error {
	if err := run.r.denier.DenyStart(ctx, fence, *e); err != nil {
		return fmt.Errorf("record the refusal of an undecided plan: %w", err)
	}

	return nil
}
