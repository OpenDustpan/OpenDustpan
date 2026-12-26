package jobstore

import (
	"context"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/job"
)

// holdKey returns the key of the hold of the phase of j.
func holdKey(j *job.Job, phase int) changehold.Key {
	return changehold.Key{
		UnitID: j.Spec.Unit.UnitID(), Cause: changehold.CauseEndNotConfirmed, Job: string(j.ID), Phase: phase,
	}
}

// beginHold stores the hold of the phase of pc when the step called name can
// change resources, in the transaction tx that records the begin of the step.
// So no change starts without its hold.
func beginHold(ctx context.Context, tx Tx, j *job.Job, pc *job.PhaseClaim, name string, now time.Time) error {
	if !changesResources(j, name) {
		return nil
	}

	return tx.InsertHold(ctx, pc.Fence.Namespace, j.Spec.Unit.Tool(), &changehold.Hold{
		Key: holdKey(j, pc.Phase), Operation: string(pc.Claim.Operation), Token: pc.Claim.Token, StartedAt: now,
		OpenedAt: time.Time{}, OpenCode: "", EndedAt: time.Time{}, EndKind: "", EndedBy: "", EndReason: "",
	})
}

// settleHold ends or opens the hold of the phase that the change a ends, in the
// transaction tx. A phase that began no change has no hold.
func settleHold(ctx context.Context, tx Tx, a *applied, now time.Time) error {
	cur, next, end := a.cur, a.next, a.change.End

	leaves := end != nil || next.Current != cur.Current || next.State.Terminal()
	if !leaves || cur.Current >= len(cur.Phases) {
		return nil
	}

	began, ended := changesOf(cur)
	if !began {
		return nil
	}

	key := holdKey(cur, cur.Current)

	if end != nil && end.Reported && ended {
		// A hold that already opened stays open: ConfirmHold does not match it.
		_, err := tx.ConfirmHold(ctx, key, end.Claim.Token, now)

		return err
	}

	_, err := tx.OpenHold(ctx, key, openCode(cur, end), now)

	return err
}

// openCode returns the reason why the end of the current phase of cur opens
// its hold.
func openCode(cur *job.Job, end *job.OperationEnd) changehold.OpenCode {
	switch {
	case end == nil && cur.State == job.StateCanceling:
		return changehold.OpenCanceled
	case end == nil:
		return changehold.OpenReconciled
	case end.Reported:
		return changehold.OpenStepNotEnded
	case beganUnder(cur, end.Claim.Token):
		return changehold.OpenGivenBack
	default:
		return changehold.OpenLeaseEnded
	}
}

// changesOf reports whether a step that can change resources began in the
// current phase of j, and whether each such step ended by itself.
func changesOf(j *job.Job) (began, ended bool) {
	ended = true

	for i := range j.Phases[j.Current].Steps {
		r := &j.Phases[j.Current].Steps[i]
		if !changesResources(j, r.Name) {
			continue
		}

		began = true
		ended = ended && !r.FinishedAt.IsZero() && changehold.EndedByItself(r.ExitCode)
	}

	return began, ended
}

// beganUnder reports whether a step that can change resources began under the
// claim token in the current phase of j.
func beganUnder(j *job.Job, token int64) bool {
	for i := range j.Phases[j.Current].Steps {
		r := &j.Phases[j.Current].Steps[i]
		if r.Token == token && changesResources(j, r.Name) {
			return true
		}
	}

	return false
}

// changesResources reports whether the step called name of j can change
// resources.
func changesResources(j *job.Job, name string) bool {
	for i := range j.Spec.Steps {
		if j.Spec.Steps[i].Name == name {
			return j.Spec.Steps[i].ChangesResources
		}
	}

	return false
}
