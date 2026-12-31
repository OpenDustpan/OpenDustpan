package jobstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/stack"
)

// holdKey returns the key of the hold of the phase of j.
func holdKey(j *job.Job, phase int) changehold.Key {
	return changehold.Key{
		UnitID: j.Spec.Unit.UnitID(), Cause: changehold.CauseEndNotConfirmed, Job: string(j.ID), Phase: phase,
	}
}

// begunStep is the begin of the step called name under the claim pc.
type begunStep struct {
	job  *job.Job
	pc   *job.PhaseClaim
	name string
	at   time.Time
}

// beginHold stores the hold of the phase of b when its step can change resources, in the transaction tx that records
// the begin of the step.
// So no change starts without its hold.
func beginHold(ctx context.Context, tx Tx, b begunStep) error {
	j, pc := b.job, b.pc
	if !changesResources(j, b.name) {
		return nil
	}

	base, err := tx.StateVersion(ctx, j.Spec.Unit.Namespace(), j.Spec.Unit.UnitID())
	if err != nil {
		return fmt.Errorf("read the base state version of the change: %w", err)
	}

	return tx.InsertHold(ctx, pc.Fence.Namespace, j.Spec.Unit.Tool(), &changehold.Hold{
		Key: holdKey(j, pc.Phase), Operation: string(pc.Claim.Operation), Token: pc.Claim.Token, StartedAt: b.at,
		OpenedAt: time.Time{}, OpenCode: "", EndedAt: time.Time{}, EndKind: "", EndedBy: "", EndReason: "",
		BaseStateVersionID: base,
		StateStored:        false,
		StateRefused:       false,
	})
}

// settleHold ends or opens the hold of the phase that the change a ends, in the
// transaction tx. A phase that began no change has no hold.
func settleHold(ctx context.Context, tx Tx, a *applied, now time.Time) error {
	cur, next, end := a.cur, a.next, a.req.change.End

	leaves := end != nil || next.Current != cur.Current || next.State.Terminal()
	if !leaves || cur.Current >= len(cur.Phases) {
		return nil
	}

	changes := changesOf(cur)
	if !changes.began {
		return nil
	}

	key := holdKey(cur, cur.Current)

	if changes.confirmedBy(end) {
		if end.UnstoredState != nil {
			return openFinalStateHold(ctx, tx, finalStateHold{
				cur: cur, next: next, key: key, code: changehold.OpenFinalStateMissing, now: now,
			})
		}

		// A hold that already opened stays open: ConfirmHold does not match it.
		result, err := tx.ConfirmHold(ctx, key, end.Claim, now)
		if err != nil {
			return err
		}

		if code, open := result.NeedsOpening(); open {
			return openFinalStateHold(ctx, tx, finalStateHold{cur: cur, next: next, key: key, code: code, now: now})
		}

		return nil
	}

	actor, ok := holdActor()
	if !ok {
		return identity.ErrDenied
	}

	event := holdOpening{key: key, unit: cur.Spec.Unit, at: now, by: actor.Subject, code: openCode(cur, end)}
	_, err := event.open(ctx, tx)

	return err
}

// openFinalStateHold keeps the hold of a timely signed result that has no
// durable final save, and records the reason in the job text without changing
// its recorded result.
type finalStateHold struct {
	cur  *job.Job
	next *job.Job
	key  changehold.Key
	code changehold.OpenCode
	now  time.Time
}

func openFinalStateHold(ctx context.Context, tx Tx, in finalStateHold) error {
	if in.next.Reason != "" {
		in.next.Reason += ": "
	}

	in.next.Reason += "no state was stored after the apply"

	actor, ok := holdActor()
	if !ok {
		return identity.ErrDenied
	}

	event := holdOpening{key: in.key, unit: in.cur.Spec.Unit, at: in.now, by: actor.Subject, code: in.code}
	_, err := event.open(ctx, tx)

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
	case end.LeaseLost:
		return changehold.OpenLeaseLost
	case end.Reported:
		return changehold.OpenStepNotEnded
	case beganUnder(cur, end.Claim.Token):
		return changehold.OpenGivenBack
	default:
		return changehold.OpenLeaseEnded
	}
}

// phaseChanges tells what the steps of a phase that can change resources did.
type phaseChanges struct {
	// began is true when such a step began.
	began bool
	// ended is true when each such step ended by itself.
	ended bool
}

// confirmedBy requires the runner's report and a natural exit for each
// changing step. The store also checks that the hold is still unopened.
func (c phaseChanges) confirmedBy(end *job.OperationEnd) bool {
	return end != nil && end.Reported && !end.LeaseLost && c.ended
}

// changesOf returns what the steps of the current phase of j did.
func changesOf(j *job.Job) phaseChanges {
	c := phaseChanges{began: false, ended: true}

	for i := range j.Phases[j.Current].Steps {
		r := &j.Phases[j.Current].Steps[i]
		if !changesResources(j, r.Name) {
			continue
		}

		c.began = true
		c.ended = c.ended && !r.FinishedAt.IsZero() && changehold.EndedByItself(r.ExitCode)
	}

	return c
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

// checkHold returns an error that wraps job.ErrChangeHold when a change hold
// stops a phase of j that changes resources. A read that fails refuses the
// phase.
func checkHold(ctx context.Context, tx Tx, j *job.Job, now time.Time) error {
	unit := j.Spec.Unit

	rows, err := tx.StandingHolds(ctx, unit.UnitID(), now)
	if err != nil {
		return err
	}

	noun := "Workspace"
	if unit.Tool() == stack.InventoryTool {
		noun = "Stack"
	}

	err = changehold.Refuse(rows, changehold.Write{Job: string(j.ID), NewClaim: false}, changehold.Unit{
		Noun: noun, Namespace: unit.Namespace().String(), Name: unit.UnitName(), ID: unit.UnitID(),
	}, now)
	if errors.Is(err, changehold.ErrHeld) {
		return fmt.Errorf("%w: %w", job.ErrChangeHold, err)
	}

	return err
}
