package jobstore

import (
	"context"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// DecidePlan stores the decision d of the gates for the plan of the queued job
// and appends e in one transaction. It does not change the state of the job, and it
// sets the wait that the decision gives, so the wait needs no write of its own. It
// returns job.ErrUnitGone and job.ErrPlanStale as the dispatch does.
func (s *Store) DecidePlan(
	ctx context.Context, expected *job.Job, d job.PlanDecision, fence namespace.Fence, e audit.Entry,
) error {
	if invalidDecisionEntry(expected, &d, &e) {
		return job.ErrInvalid
	}

	return s.changeQueued(ctx, expected, fence, e, func(tx Tx, cur *job.Job, now time.Time) (bool, error) {
		// Defense in depth: the reconcile gives the decision of the plan that it
		// read. This check on the locked row stays so that a decision for another
		// plan, or a second decision, never replaces the first one. It does not
		// rely on the reconcile.
		if err := job.QueuedPlanDecision(cur, &d); err != nil {
			return false, err
		}

		if err := checkStoredPlan(ctx, tx, cur); err != nil {
			return false, err
		}

		d.At = now
		cur.Phases[cur.Current].Decision = &d
		cur.Wait, cur.WaitsFor = d.Wait(), ""

		return true, nil
	})
}

// StartPlan stores the start of the apply by a person in the decision of the
// queued job, clears the wait and appends e in one transaction. It returns
// job.ErrUnitGone and job.ErrPlanStale as the dispatch does.
func (s *Store) StartPlan(
	ctx context.Context, expected *job.Job, start job.PlanStart, fence namespace.Fence, e audit.Entry,
) error {
	if start.Subject == "" || start.PrincipalID == "" || start.Subject != e.Subject ||
		invalidEntryOf(expected, &e, audit.OutcomeSuccess) {
		return job.ErrInvalid
	}

	return s.changeQueued(ctx, expected, fence, e, func(tx Tx, cur *job.Job, now time.Time) (bool, error) {
		// Defense in depth: the service checks the same rule on the job that it
		// read. This check on the locked row stays so that a start never answers
		// another decision than the one that the person read, and never a deny. It
		// does not rely on the service.
		if err := job.QueuedPlanStart(cur, start.Decision); err != nil {
			return false, err
		}

		if err := checkStoredPlan(ctx, tx, cur); err != nil {
			return false, err
		}

		start.At = now
		cur.Phases[cur.Current].Decision.Start = &start
		cur.Wait, cur.WaitsFor = job.WaitNone, ""

		return true, nil
	})
}

// checkStoredPlan returns job.ErrUnitGone when the unit of j is not in the
// inventory, and the error of job.CheckPlan for a plan that read another state
// version than the current one or that was redacted. The dispatch checks the age
// of the plan.
func checkStoredPlan(ctx context.Context, tx Tx, j *job.Job) error {
	if !job.NeedsPlanDecision(j) {
		return fmt.Errorf("%w: the job waits for no plan decision", job.ErrInvalid)
	}

	unit := j.Spec.Unit

	_, found, err := tx.UnitNamespace(ctx, unit.UnitID())
	if err != nil {
		return err
	}

	if !found {
		return fmt.Errorf("check the stored plan: %w", job.ErrUnitGone)
	}

	current, err := tx.StateVersion(ctx, unit.Namespace(), unit.UnitID())
	if err != nil {
		return err
	}

	if err := job.CheckPlan(j.Phases[j.Current-1].Plan, nil, current, time.Time{}); err != nil {
		return fmt.Errorf("check the stored plan: %w", err)
	}

	return nil
}

// invalidDecisionEntry reports whether e is not the entry of the decision d
// for the job expected. Each result but an allow has the outcome denied.
func invalidDecisionEntry(expected *job.Job, d *job.PlanDecision, e *audit.Entry) bool {
	want := audit.OutcomeSuccess
	if d.Result != gate.ResultAllow {
		want = audit.OutcomeDenied
	}

	return invalidEntryOf(expected, e, want)
}

// invalidEntryOf reports whether e is not an entry with the outcome want for the
// job expected.
func invalidEntryOf(expected *job.Job, e *audit.Entry, want audit.Outcome) bool {
	return expected == nil || e.JobID != string(expected.ID) || e.Object != expected.Spec.Unit.String() ||
		e.ObjectID != expected.Spec.Unit.UnitID() || e.Outcome != want || e.Reason == ""
}
