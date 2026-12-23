package jobstore

import (
	"context"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// DecidePlan stores the decision d of the gates for the plan of the queued job
// and appends e in one transaction. It does not change the state of the job.
func (s *Store) DecidePlan(
	ctx context.Context, expected *job.Job, d job.PlanDecision, fence namespace.Fence, e audit.Entry,
) error {
	if invalidDecisionEntry(expected, &d, &e) {
		return job.ErrInvalid
	}

	entries := []audit.Entry{e}
	if err := checkEntries(entries, fence); err != nil {
		return err
	}

	return s.run.Write(ctx, fence, func(tx Tx) error {
		cur, err := loadJob(ctx, tx, expected.ID, fence.Namespace)
		if err != nil {
			return err
		}

		if staleDefaultJob(&cur, expected) || cur.State != job.StateQueued {
			return job.ErrConflict
		}

		if unitErr := checkUnitNamespace(ctx, tx, &cur, fence.Namespace); unitErr != nil {
			return unitErr
		}

		// Defense in depth: the reconcile gives the decision of the plan that it
		// read. This check on the locked row stays so that a decision for another
		// plan, or a second decision, never replaces the first one. It does not
		// rely on the reconcile.
		if checkErr := job.QueuedPlanDecision(&cur, &d); checkErr != nil {
			return checkErr
		}

		now, err := tx.Now(ctx)
		if err != nil {
			return err
		}

		d.At = now
		cur.Phases[cur.Current].Decision = &d
		cur.Wait = job.WaitNone
		cur.UpdatedAt = nextUpdateAt(now, cur.UpdatedAt)
		cur.Version++

		if updateErr := update(ctx, tx, &cur, expected.Version); updateErr != nil {
			return updateErr
		}

		return tx.AppendAudit(ctx, entries)
	})
}

// invalidDecisionEntry reports whether e is not the entry of the decision d
// for the job expected. A deny has the outcome denied.
func invalidDecisionEntry(expected *job.Job, d *job.PlanDecision, e *audit.Entry) bool {
	want := audit.OutcomeSuccess
	if d.Result == gate.ResultDeny {
		want = audit.OutcomeDenied
	}

	return expected == nil || e.JobID != string(expected.ID) || e.Object != expected.Spec.Unit.String() ||
		e.ObjectID != expected.Spec.Unit.UnitID() || e.Outcome != want || e.Reason == ""
}
