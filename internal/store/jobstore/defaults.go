package jobstore

import (
	"context"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// RequireDefaults adds the approval wait and its audit entry in one transaction.
func (s *Store) RequireDefaults(
	ctx context.Context,
	expected *job.Job,
	defaults []job.Gate,
	fence namespace.Fence,
	e audit.Entry,
) error {
	if invalidDefaultEntry(expected, e) {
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
		if staleDefaultJob(&cur, expected) {
			return job.ErrConflict
		}
		if unitErr := checkUnitNamespace(ctx, tx, &cur, fence.Namespace); unitErr != nil {
			return unitErr
		}
		// Defense in depth: repeat the merge on the locked row. The caller
		// cannot supply a replacement for a stored gate or its approvals.
		gates, changed, err := job.QueuedDefaults(&cur, defaults)
		if err != nil || !changed {
			return job.ErrInvalid
		}
		now, err := tx.Now(ctx)
		if err != nil {
			return err
		}
		cur.Phases[cur.Current].Gates = gates
		from := cur.State
		cur.State = job.StateAwaitingApproval
		cur.Reason = job.ReasonApprovalDefault
		cur.Wait, cur.WaitsFor = job.WaitNone, ""
		cur.StateChangedAt = now
		cur.UpdatedAt = nextUpdateAt(now, cur.UpdatedAt)
		cur.Version++
		t := transition{from: from, next: &cur, at: now, by: actorOf(entries)}
		if updateErr := updateAndNotify(ctx, tx, t, expected.Version); updateErr != nil {
			return updateErr
		}
		return tx.AppendAudit(ctx, entries)
	})
}

func invalidDefaultEntry(expected *job.Job, e audit.Entry) bool {
	return expected == nil || e.JobID != string(expected.ID) || e.Object != expected.Spec.Unit.String() ||
		e.ObjectID != expected.Spec.Unit.UnitID() ||
		e.Outcome != audit.OutcomeSuccess ||
		e.Reason == ""
}

func staleDefaultJob(cur, expected *job.Job) bool {
	return cur.Version != expected.Version || cur.Current != expected.Current || cur.StartedBy != expected.StartedBy ||
		cur.NamespaceID != expected.NamespaceID ||
		cur.Spec.Unit != expected.Spec.Unit ||
		cur.Spec.Operation != expected.Spec.Operation ||
		cur.Spec.Executor != expected.Spec.Executor ||
		cur.Spec.Purpose != expected.Spec.Purpose
}
