package job

import (
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/gate"
)

// The refusals of an apply phase by the decision of its plan.
var (
	// ErrPlanUndecided reports an apply phase whose stored plan has no
	// decision of the gates, or a decision that names another plan.
	ErrPlanUndecided = errors.New("the gates did not decide the stored plan")
	// ErrPlanDenied reports an apply phase whose stored plan the gates denied.
	ErrPlanDenied = errors.New("a gate denied the stored plan")
)

// PlanDecision is the decision of the gates of change.planned for one stored
// plan. The apply phase after the plan phase holds it.
type PlanDecision struct {
	// Record is the ID of the decision record. The record holds the facts, the
	// gates and their messages.
	Record gate.RecordID
	// Result is gate.ResultAllow or gate.ResultDeny. A warn needs a person who
	// starts the apply, and open approvals need the approvals. The job cannot
	// record either of them, so both are no decision, and the job waits.
	Result gate.Result
	// Plan is the plan that the gates decided. A decision never holds for
	// another plan.
	Plan PlanBinding
	// At is the time of the write of the decision. The store sets it.
	At time.Time
}

// Validate returns an error that wraps ErrInvalid for a decision that a store
// must not keep: no valid record ID, a result that does not decide, or no plan.
// A warn and open approvals need a person, so they do not decide yet.
func (d *PlanDecision) Validate() error {
	if d == nil {
		return fmt.Errorf("%w: no plan decision", ErrInvalid)
	}

	if _, err := gate.ParseRecordID(string(d.Record)); err != nil {
		return fmt.Errorf("%w: plan decision: %w", ErrInvalid, err)
	}

	if d.Plan.Plan == "" {
		return fmt.Errorf("%w: the plan decision %s names no plan", ErrInvalid, d.Record)
	}

	// An allowlist: each other result decides nothing.
	if d.Result != gate.ResultAllow && d.Result != gate.ResultDeny {
		return fmt.Errorf("%w: the plan decision %s has the result %q", ErrInvalid, d.Record, d.Result)
	}

	return nil
}

// NeedsPlanDecision reports whether the current phase of j is an apply phase
// after a plan phase. Such a phase starts only with a decision for the plan.
func NeedsPlanDecision(j *Job) bool {
	return j != nil && j.Current > 0 && j.Current < len(j.Phases) && j.Phases[j.Current].Kind == PhaseApply &&
		j.Phases[j.Current-1].Kind == PhasePlan
}

// CheckPlanDecision returns nil when the gates let the current phase of j
// start: the phase needs no decision, or it holds a valid decision for the
// stored plan that is not a deny. Else it returns ErrPlanUndecided or
// ErrPlanDenied.
func CheckPlanDecision(j *Job) error {
	if !NeedsPlanDecision(j) {
		return nil
	}

	d, plan := j.Phases[j.Current].Decision, j.Phases[j.Current-1].Plan
	if d == nil || plan == nil || d.Plan != plan.Binding() {
		return fmt.Errorf("%w: job %s, phase %d", ErrPlanUndecided, j.ID, j.Current)
	}

	// Defense in depth: the store validates a decision before it keeps it. This
	// check stays so that a row that a restore or another version wrote cannot
	// start an apply with a result that no gate gives. It does not rely on the
	// store.
	if err := d.Validate(); err != nil {
		return fmt.Errorf("%w: job %s: %w", ErrPlanUndecided, j.ID, err)
	}

	if d.Result == gate.ResultDeny {
		return fmt.Errorf("%w: decision record %s", ErrPlanDenied, d.Record)
	}

	return nil
}

// QueuedPlanDecision checks that d is the first decision for the stored plan
// of the queued job j. It returns ErrInvalid for a decision that is not valid,
// for a job that needs none, for another plan than the stored one, and for a
// plan that has a decision. So a second decision never replaces a deny.
func QueuedPlanDecision(j *Job, d *PlanDecision) error {
	if err := d.Validate(); err != nil {
		return err
	}

	if !NeedsPlanDecision(j) || j.State != StateQueued {
		return fmt.Errorf("%w: the job waits for no plan decision", ErrInvalid)
	}

	plan := j.Phases[j.Current-1].Plan
	if plan == nil || plan.Binding() != d.Plan {
		return fmt.Errorf("%w: the decision %s is for another plan than job %s has", ErrInvalid, d.Record, j.ID)
	}

	// A stored decision that is not valid, for example one of another version,
	// decides nothing, so a new decision can replace it.
	if old := j.Phases[j.Current].Decision; old != nil && old.Plan == d.Plan && old.Validate() == nil {
		return fmt.Errorf("%w: the plan of job %s has the decision %s", ErrInvalid, j.ID, old.Record)
	}

	return nil
}
