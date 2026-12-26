package jobstore

import (
	"context"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Hold keeps the queued job at the wait h and appends the denied entry e in one
// transaction. It changes no gate and no approval.
func (s *Store) Hold(
	ctx context.Context, expected *job.Job, h job.WaitHold, fence namespace.Fence, e audit.Entry,
) error {
	if invalidHoldEntry(expected, e) {
		return job.ErrInvalid
	}

	// Defense in depth: the reconcile builds the hold from the errors of the store.
	// This check stays so that a new caller cannot store text as a holder.
	if err := h.Validate(); err != nil {
		return err
	}

	return s.changeQueued(ctx, expected, fence, e, func(_ Tx, cur *job.Job, _ time.Time) (bool, error) {
		cur.Wait, cur.WaitsFor = h.Reason, h.For

		return true, nil
	})
}

// HoldPlan keeps the queued job at job.WaitPlanGates and appends the denied
// entry e in one transaction. A job that has this wait stays as it is, with no
// new entry. It returns job.ErrUnitGone and job.ErrPlanStale as the dispatch
// does, so that such a job does not wait for the gates.
func (s *Store) HoldPlan(ctx context.Context, expected *job.Job, fence namespace.Fence, e audit.Entry) error {
	if invalidHoldEntry(expected, e) {
		return job.ErrInvalid
	}

	return s.changeQueued(ctx, expected, fence, e, func(tx Tx, cur *job.Job, _ time.Time) (bool, error) {
		if err := checkStoredPlan(ctx, tx, cur); err != nil {
			return false, err
		}

		held := cur.Wait == job.WaitPlanGates
		cur.Wait, cur.WaitsFor = job.WaitPlanGates, ""

		return !held, nil
	})
}

// queuedEdit changes the queued job cur at the time now. It reports false when
// there is nothing to write.
type queuedEdit func(tx Tx, cur *job.Job, now time.Time) (bool, error)

// changeQueued makes edit on the queued job expected and appends e, in one
// transaction. An edit with nothing to write appends nothing.
func (s *Store) changeQueued(
	ctx context.Context, expected *job.Job, fence namespace.Fence, e audit.Entry, edit queuedEdit,
) error {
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

		now, err := tx.Now(ctx)
		if err != nil {
			return err
		}

		write, err := edit(tx, &cur, now)
		if err != nil || !write {
			return err
		}

		if unitErr := checkUnitNamespace(ctx, tx, &cur, fence.Namespace); unitErr != nil {
			return unitErr
		}

		cur.UpdatedAt = nextUpdateAt(now, cur.UpdatedAt)
		cur.Version++

		if updateErr := update(ctx, tx, &cur, expected.Version); updateErr != nil {
			return updateErr
		}

		return tx.AppendAudit(ctx, entries)
	})
}

// invalidHoldEntry reports whether e is not the denied entry of a refused
// dispatch of the job expected.
func invalidHoldEntry(expected *job.Job, e audit.Entry) bool {
	return expected == nil || e.JobID != string(expected.ID) || e.Object != expected.Spec.Unit.String() ||
		e.ObjectID != expected.Spec.Unit.UnitID() ||
		e.Outcome != audit.OutcomeDenied ||
		e.Reason == ""
}
