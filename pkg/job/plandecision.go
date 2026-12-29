package job

import (
	"errors"
	"fmt"
	"slices"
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
	// ErrPlanHeld reports an apply phase whose stored plan has a decision that
	// neither allows nor denies it: a warn, open approvals or an error.
	ErrPlanHeld = errors.New("the gates did not allow the stored plan")
)

// PlanDecision is the decision of the gates of change.planned for one stored
// plan. The apply phase after the plan phase holds it.
type PlanDecision struct {
	// Record is the ID of the decision record. The record holds the facts, the
	// gates and their messages.
	Record gate.RecordID
	// Result is the result of the decision record. Only gate.ResultAllow lets
	// the apply start, and gate.ResultDeny ends the job. A warn needs a person
	// who starts the apply (Start), and open approvals need the approvals. The job
	// cannot record those, so it waits. An error waits too.
	Result gate.Result
	// Plan is the plan that the gates decided. A decision never holds for
	// another plan.
	Plan PlanBinding
	// At is the time of the write of the decision. The store sets it.
	At time.Time
	// Start is the start of the apply by a person after a warn, or nil.
	Start *PlanStart
}

// Validate returns an error that wraps ErrInvalid for a decision that a store
// must not keep: no valid record ID, an unknown result, or no plan.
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

	if !slices.Contains([]gate.Result{
		gate.ResultAllow, gate.ResultWarn, gate.ResultAwaitingApproval, gate.ResultDeny, gate.ResultError,
	}, d.Result) {
		return fmt.Errorf("%w: the plan decision %s has the result %q", ErrInvalid, d.Record, d.Result)
	}

	if d.Start != nil && !d.Start.answers(d) {
		return fmt.Errorf("%w: the plan decision %s has a start that does not answer it", ErrInvalid, d.Record)
	}

	return nil
}

// planRetryAfter is the time after an evaluation that ended in an error, until
// the reconcile asks the gates again. Each evaluation writes a decision record,
// so an evaluation at each run would fill the store.
const planRetryAfter = 10 * time.Minute

// Wait returns the wait of a queued job with the decision d. An allow holds
// nothing, and a deny ends the job.
func (d *PlanDecision) Wait() WaitReason {
	if d.Result == gate.ResultAllow || d.Result == gate.ResultDeny {
		return WaitNone
	}

	return WaitPlanGates
}

// NextEvaluation returns the first time at which the reconcile asks the gates
// again. It returns false for a decision that stays: only an error is asked again.
func (d *PlanDecision) NextEvaluation() (time.Time, bool) {
	if d.Result != gate.ResultError {
		return time.Time{}, false
	}

	return d.At.Add(planRetryAfter), true
}

// The reasons why the server cannot ask the gates about a plan. A new evaluation
// never helps until a person changes the principal or starts a new job.
var (
	// ErrPlanStarter means that the principal that started the job is deleted,
	// disabled, replaced or an agent.
	ErrPlanStarter = errors.New("the principal that started the job is deleted, disabled, replaced or an agent")
	// ErrPlanCredential means that the job has no credential kind that the gates
	// know.
	ErrPlanCredential = errors.New("the job does not name a credential of its start that the gates know")
)

// NeedsPlanDecision reports whether the current phase of j is an apply phase
// after a plan phase. Such a phase starts only with a decision for the plan.
func NeedsPlanDecision(j *Job) bool {
	return j != nil && j.Current > 0 && j.Current < len(j.Phases) && j.Phases[j.Current].Kind == PhaseApply &&
		j.Phases[j.Current-1].Kind == PhasePlan
}

// CheckPlanDecision returns nil when the gates let the current phase of j
// start: the phase needs no decision, or it holds a valid decision for the
// stored plan that allows it, or a warn that a person answered. Else it returns ErrPlanUndecided, ErrPlanDenied or
// ErrPlanHeld.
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

	// An allowlist: an allow starts the apply, and a warn that a person answered.
	if d.Start.answers(d) {
		return nil
	}

	switch d.Result {
	case gate.ResultAllow:
		return nil
	case gate.ResultDeny:
		return fmt.Errorf("%w: decision record %s", ErrPlanDenied, d.Record)
	case gate.ResultWarn, gate.ResultAwaitingApproval, gate.ResultError:
		return fmt.Errorf("%w: %s, decision record %s", ErrPlanHeld, d.Result, d.Record)
	default:
		return fmt.Errorf("%w: job %s", ErrPlanUndecided, j.ID)
	}
}

// QueuedPlanDecision checks that d is the first decision for the stored plan
// of the queued job j. It returns ErrInvalid for a decision that is not valid,
// for a job that needs none, for another plan than the stored one, and for a
// plan that has a decision. So a second decision never replaces a deny. Only a
// new decision after an error replaces the old one, because no gate decided.
func QueuedPlanDecision(j *Job, d *PlanDecision) error {
	if err := d.Validate(); err != nil {
		return err
	}

	// The gates never start an apply. Only StartPlan adds the start of a person.
	if d.Start != nil {
		return fmt.Errorf("%w: a new plan decision has no start", ErrInvalid)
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
	if old := j.Phases[j.Current].Decision; old != nil && old.Plan == d.Plan && old.Validate() == nil &&
		old.Result != gate.ResultError {
		return fmt.Errorf("%w: the plan of job %s has the decision %s", ErrInvalid, j.ID, old.Record)
	}

	return nil
}
