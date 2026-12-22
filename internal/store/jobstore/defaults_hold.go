package jobstore

import (
	"context"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// HoldDefaults keeps the queued job at job.WaitApprovalDefaults and appends
// the denied entry e in one transaction. It changes no gate and no approval.
func (s *Store) HoldDefaults(ctx context.Context, expected *job.Job, fence namespace.Fence, e audit.Entry) error {
	if invalidHoldEntry(expected, e) {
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

		// Defense in depth: the reconcile reads a queued job. This check
		// stays so that a caller with an old copy cannot move a job that
		// another writer moved, and it does not rely on the reconcile.
		if staleDefaultJob(&cur, expected) || cur.State != job.StateQueued {
			return job.ErrConflict
		}

		if unitErr := checkUnitNamespace(ctx, tx, &cur, fence.Namespace); unitErr != nil {
			return unitErr
		}

		now, err := tx.Now(ctx)
		if err != nil {
			return err
		}

		cur.Wait = job.WaitApprovalDefaults
		cur.UpdatedAt = nextUpdateAt(now, cur.UpdatedAt)
		cur.Version++

		if updateErr := update(ctx, tx, &cur, expected.Version); updateErr != nil {
			return updateErr
		}

		return tx.AppendAudit(ctx, entries)
	})
}

// invalidHoldEntry reports whether e is not the denied entry of the recheck
// of the job expected.
func invalidHoldEntry(expected *job.Job, e audit.Entry) bool {
	return expected == nil || e.JobID != string(expected.ID) || e.Object != expected.Spec.Unit.String() ||
		e.ObjectID != expected.Spec.Unit.UnitID() ||
		e.Outcome != audit.OutcomeDenied ||
		e.Reason == ""
}
