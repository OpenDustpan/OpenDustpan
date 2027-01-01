package jobstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// dispatchTimes holds the two times that the rules of a dispatch read: the
// oldest creation time of a plan that an apply phase may use, and the time
// of the dispatch on the clock of the database.
type dispatchTimes struct {
	notBefore time.Time
	now       time.Time
}

// checkLimits returns a *job.LimitError when the unit or its namespace has the
// largest count of open jobs.
func checkLimits(ctx context.Context, tx Tx, ns namespace.Name, unitID string) error {
	perUnit, err := tx.CountOpen(ctx, ns, unitID)
	if err != nil {
		return err
	}

	if full := job.CheckUnitOpen(unitID, perUnit); full != nil {
		return full
	}

	perNamespace, err := tx.CountOpen(ctx, ns, "")
	if err != nil {
		return err
	}

	return job.CheckNamespaceOpen(ns, perNamespace)
}

// startDispatch checks the rules of the dispatch of the current phase of j
// and starts its operation.
func startDispatch(ctx context.Context, tx Tx, j *job.Job, d *durable.StartRequest, at dispatchTimes) error {
	if err := checkDispatch(ctx, tx, j, at); err != nil {
		return err
	}

	if j.Current >= len(j.Phases) {
		return fmt.Errorf("%w: job %s has no phase to dispatch", job.ErrInvalid, j.ID)
	}

	// The operation takes the required labels from the stored spec, never
	// from the caller, so the claim of each phase matches the labels of the
	// job.
	start := d.WithLabels(j.Spec.RequiredLabels())
	// Defense in depth: derive the version from the stored phase even when
	// a caller supplies a lower version than the service would select.
	version, err := j.Spec.AssignmentVersion(j.Phases[j.Current].Kind)
	if err != nil {
		return err
	}
	// An older server may request version 2 even without a time limit.
	// Keep its claim restriction when the assignment fits that version.
	start.Version = max(start.Version, version)
	if !job.AssignmentMatches(start.Version, version) {
		return fmt.Errorf("%w: the assignment version does not match the phase", job.ErrInvalid)
	}

	op, err := tx.StartOperation(ctx, &start)
	if err != nil {
		return fmt.Errorf("start %s: %w", d.Kind, err)
	}

	if err := restartPhase(ctx, tx, j, durable.ID(op)); err != nil {
		return err
	}

	j.Phases[j.Current].Operation = op

	return nil
}

// restartPhase starts the operation op of the current phase of j again when the
// phase had a claim: a plan phase after a replan, or a phase that changes after a
// hold. Its start key names the operation of the run before, which has ended, and
// no runner can claim an ended operation. A phase with no claim has a new
// operation.
//
// Defense in depth: no event sends a phase that began a change back to the
// queue, and the reconcile refuses such a job. This check relies on neither, so
// that a damaged row or a new caller never repeats a change of resources. A
// restore can bring back a job row that is older than its operation. So the last
// claim of the operation of a phase that changes must be the one that the row
// knows.
func restartPhase(ctx context.Context, tx Tx, j *job.Job, op durable.ID) error {
	p := &j.Phases[j.Current]
	last := AnyClaim

	switch {
	case p.Kind.Changes() && p.Claims > 0 && !j.CanRunHeldAgain():
		return fmt.Errorf("%w: the phase %s had a claim, and it was not held", job.ErrInvalid, p.Kind)
	case p.Kind.Changes():
		last = p.HeldToken
	case p.Claims == 0:
		return nil
	default:
	}

	if err := tx.RestartOperation(ctx, op, last); err != nil {
		return fmt.Errorf("restart %s: %w", op, err)
	}

	p.HeldToken = 0

	return nil
}

// checkDispatch checks the rules of the dispatch of the current phase of j
// at now: the manual lock, the unit, the freeze, the change hold and the plans.
func checkDispatch(ctx context.Context, tx Tx, j *job.Job, at dispatchTimes) error {
	if j.Current >= len(j.Phases) {
		return nil
	}

	// The manual lock stops the dispatch of every phase, and no break-glass
	// passes it.
	if err := checkManualLock(ctx, tx, j); err != nil {
		return err
	}

	if !j.Phases[j.Current].Kind.Changes() {
		return nil
	}

	if err := checkUnit(ctx, tx, j); err != nil {
		return err
	}

	if err := checkFreeze(ctx, tx, j, at.now); err != nil {
		return err
	}

	if err := checkHold(ctx, tx, j, at.now); err != nil {
		return err
	}

	return checkPlans(ctx, tx, j, at.notBefore)
}

// checkManualLock returns ErrLocked when a manual lock covers the unit of j.
// It reads the lock in the transaction of the dispatch, with the coverage of
// manuallock.Store.CoveringLock. It returns job.ErrUnitGone for a unit that is
// not in the inventory, and fails closed.
func checkManualLock(ctx context.Context, tx Tx, j *job.Job) error {
	unit := j.Spec.Unit

	// The lookup uses the stable unit ID, not the name that the spec stored at
	// the start: a rename of the unit must not hide its locks. A unit that
	// is not in the inventory fails the dispatch, because no lock can be read.
	locks, err := tx.CoveringLocks(ctx, unit.Namespace(), unit.UnitID())
	if errors.Is(err, ErrUnitNotInInventory) {
		return fmt.Errorf("check the manual locks of unit %s: %w: %w", unit, job.ErrUnitGone, err)
	}

	if err != nil {
		return fmt.Errorf("check the manual locks of unit %s: %w", unit, err)
	}

	if len(locks) == 0 {
		return nil
	}

	return fmt.Errorf(
		"%w: %w",
		job.ErrLocked,
		&manuallock.LockedError{
			Lock: locks[0],
			Unit: collection.UnitRef{Namespace: unit.Namespace(), Tool: unit.Tool(), Name: unit.UnitName()},
			Noun: "unit", Name: unit.String(),
		},
	)
}

// checkUnit returns ErrUnitBusy when another job holds the unit for a
// change. The partial unique index on the jobs table holds the same rule at
// the write; this read gives the answer before the write and names the job.
func checkUnit(ctx context.Context, tx Tx, j *job.Job) error {
	other, busy, err := tx.HolderOf(ctx, j.Spec.Unit.Namespace(), j.Spec.Unit.UnitID(), j.ID)
	if err != nil {
		return err
	}

	if busy {
		return &job.BusyError{Holder: other, Unit: j.Spec.Unit}
	}

	return nil
}

// checkFreeze returns ErrFrozen when a freeze of the namespace of j is
// active at now and j has no break-glass for that freeze. A break-glass
// passes only the freeze that it names. It does not pass an ended freeze or a
// later one.
//
// Defense in depth: the start service sets BreakGlass.Freeze from the active
// freeze after it checks namespace:break-freeze. This check stays so that a
// caller that builds a break-glass of its own, or one that names a freeze that
// has ended, cannot pass a freeze. It does not rely on the service or on the
// route.
func checkFreeze(ctx context.Context, tx Tx, j *job.Job, now time.Time) error {
	id, frozen, err := tx.ActiveFreeze(ctx, j.Spec.Unit.Namespace(), now)
	if err != nil {
		return err
	}

	if !frozen {
		return nil
	}

	if j.BreakGlass != nil && j.BreakGlass.Freeze == id {
		return nil
	}

	return &job.FrozenError{Freeze: id}
}

// checkPlans checks the plans of the plan phase before the current phase
// of j, the binding of each approval of the current phase, and the decision of
// the gates for the plan.
func checkPlans(ctx context.Context, tx Tx, j *job.Job, notBefore time.Time) error {
	if j.Current == 0 || j.Phases[j.Current-1].Kind != job.PhasePlan {
		return nil
	}

	current, err := tx.StateVersion(ctx, j.Spec.Unit.Namespace(), j.Spec.Unit.UnitID())
	if err != nil {
		return err
	}

	plan := j.Phases[j.Current-1].Plan
	bindings := []*job.PlanBinding{nil}

	approvals := j.Phases[j.Current].Approvals
	for i := range approvals {
		if approvals[i].Plan != nil {
			bindings = append(bindings, approvals[i].Plan)
		}
	}

	for _, b := range bindings {
		if err := job.CheckPlan(plan, b, current, notBefore); err != nil {
			return fmt.Errorf("dispatch of phase %d: %w", j.Current, err)
		}
	}

	// Defense in depth: the reconcile asks the gates before it dispatches. This
	// check stays so that no other caller of the store starts an apply that the
	// gates did not decide or that they denied. It does not rely on the
	// reconcile.
	if err := job.CheckPlanDecision(j); err != nil {
		return fmt.Errorf("dispatch of phase %d: %w", j.Current, err)
	}

	return nil
}
