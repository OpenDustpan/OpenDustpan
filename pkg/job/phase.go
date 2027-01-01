package job

import (
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/pkg/audit"
)

// DefaultPhases returns the phases of a job of op through k:
//
//	executor    operation  phases
//	runner      plan       [plan]
//	runner      apply      [plan apply]
//	runner      destroy    [plan apply]
//	runner      refresh    [apply]
//	write-back  apply      [deliver]
//
// A drift check (PurposeDriftCheck) is the operation refresh with the one
// phase plan. See PhasesFor.
//
// An apply and a destroy plan first, so that a person can read the plan and
// a gate can bind its approvals to it. It returns ErrUnsupported for a
// write-back of another operation, and ErrInvalid for an unknown executor or
// operation.
func DefaultPhases(k ExecutorKind, op Operation) ([]PhaseKind, error) {
	return PhasesFor(k, op, PurposeNone)
}

// PhasesFor returns the phases of a job of op and purpose p through k. With
// no purpose it is DefaultPhases. A drift check has the one phase plan: it
// reads the real resources and changes none, so it never holds the unit. It
// returns ErrUnsupported for a drift check through write-back, and ErrInvalid
// for a drift check of an operation other than refresh, and for an unknown
// purpose.
func PhasesFor(k ExecutorKind, op Operation, p Purpose) ([]PhaseKind, error) {
	if !p.Valid() {
		return nil, fmt.Errorf("%w: unknown purpose %q", ErrInvalid, p)
	}

	if _, err := startActionFor(k, op, p); err != nil {
		return nil, err
	}

	if p == PurposeDriftCheck {
		return []PhaseKind{PhasePlan}, nil
	}

	if k == ExecutorWriteBack {
		return []PhaseKind{PhaseDeliver}, nil
	}

	switch op {
	case OperationPlan:
		return []PhaseKind{PhasePlan}, nil
	case OperationRefresh:
		return []PhaseKind{PhaseApply}, nil
	case OperationApply, OperationDestroy:
		return []PhaseKind{PhasePlan, PhaseApply}, nil
	default:
		return nil, fmt.Errorf("%w: unknown operation %q", ErrInvalid, op)
	}
}

// FinishEvent returns the event of the end of a phase of kind k with o.
// Last is true for the last phase of the job. A phase that did not succeed
// gives EventPhaseFailed. A deliver phase that succeeded gives
// EventDelivered, because the job then waits for the state version.
func FinishEvent(k PhaseKind, last bool, o Outcome) Event {
	switch {
	case !o.Succeeded:
		return EventPhaseFailed
	case k == PhaseDeliver:
		return EventDelivered
	case last:
		return EventLastPhaseDone
	default:
		return EventPhaseDone
	}
}

// exitNone is the exit code of a step that did not start, or whose process the
// launcher lost. A step that a signal ended has 128 plus the signal number.
const exitNone = -1

// CheckSuccess returns an error that wraps ErrUnprovenSuccess when the records of the
// phase do not support a success that the executor of the claim token reports.
// The report comes from a runner, so the server believes the step records only.
//
// Each step of a phase that a runner runs needs an end record under this claim,
// with the exit code 0 or with AllowFailure. The phase needs one step or more,
// and an apply phase needs a step that can change resources and that ended by
// itself, also when the step may fail: a phase that ran nothing did not do its
// work. A plan phase also needs a stored plan with each part that its steps
// declare. A deliver phase has no steps, and its delivery record supports it.
func CheckSuccess(j *Job, phase int, token int64) error {
	if phase < 0 || phase >= len(j.Phases) {
		return fmt.Errorf("%w: job %s has no phase %d", ErrInvalid, j.ID, phase)
	}

	p := &j.Phases[phase]
	if p.Kind == PhaseDeliver {
		if j.Delivery == nil {
			return unproven("the deliver phase has no delivery")
		}

		return nil
	}

	work, err := stepsEnded(j, p, token)

	switch {
	case err != nil:
		return err
	case !work.ran:
		return unproven("the %s phase has no step", p.Kind)
	case p.Kind == PhaseApply && !work.changed:
		return unproven("the apply phase ran no step that can change resources")
	default:
		return checkDeclaredPlan(j, p)
	}
}

// checkDeclaredPlan returns an error that wraps ErrUnprovenSuccess when a step of
// the plan phase p declares a part of a plan that the stored plan of p does not
// have. It returns nil for another phase. A launcher stores the plan of a phase
// that succeeds, also when a step of it may fail. The plan can come from an earlier
// claim of the phase: a phase keeps one stored plan after a takeover.
func checkDeclaredPlan(j *Job, p *Phase) error {
	if p.Kind != PhasePlan {
		return nil
	}

	for i := range j.Spec.Steps {
		s := &j.Spec.Steps[i]
		if s.Phase != p.Kind {
			continue
		}

		for _, o := range s.Outputs {
			if p.Plan == nil || p.Plan.Part(o.Kind) == nil {
				return unproven(
					"the step %q declares the output %s, and the server has no plan with it",
					s.Name,
					o.Kind,
				)
			}
		}
	}

	return nil
}

// phaseWork is what the steps of a phase did under one claim.
type phaseWork struct {
	// ran reports whether the phase has a step.
	ran bool
	// changed reports whether a step that can change resources ended by itself.
	changed bool
}

// stepsEnded checks the end record of each step of the phase p under the claim
// token, and returns what the steps did.
func stepsEnded(j *Job, p *Phase, token int64) (phaseWork, error) {
	work := phaseWork{ran: false, changed: false}

	for i := range j.Spec.Steps {
		s := &j.Spec.Steps[i]
		if s.Phase != p.Kind {
			continue
		}

		if err := checkStepEnded(p, s, token); err != nil {
			return work, err
		}

		work.ran = true
		work.changed = work.changed ||
			s.ChangesResources && p.Steps[recordIndex(p, token, s.Name)].ExitCode != exitNone
	}

	return work, nil
}

// checkStepEnded returns an error that wraps ErrUnprovenSuccess when the step s has no
// end record under the claim token, or ended with an exit code that fails the
// phase.
func checkStepEnded(p *Phase, s *Step, token int64) error {
	i := recordIndex(p, token, s.Name)
	if i < 0 || p.Steps[i].FinishedAt.IsZero() {
		return unproven("the step %q has no end record under this claim", s.Name)
	}

	if exit := p.Steps[i].ExitCode; exit != 0 && !s.AllowFailure {
		return unproven("the step %q ended with the exit code %d", s.Name, exit)
	}

	return nil
}

// unproven returns an error that wraps ErrInvalid and ErrUnprovenSuccess, with
// the reason that format and args give.
func unproven(format string, args ...any) error {
	return fmt.Errorf("%w: %w: %s", ErrInvalid, ErrUnprovenSuccess, fmt.Sprintf(format, args...))
}

// AfterLostClaim returns the event for a phase whose claim ended with no
// end write. records are the step records of every claim of the phase so
// far. ev is EventClaim for a takeover of the operation by a new claim, or
// EventRelease for an executor that gives the phase back.
//
// When any earlier claim recorded the begin of a step that changes
// resources, the phase fails, whether or not that claim recorded the end
// of the step: the change may be half done, or done, and a new run of the
// phase would repeat it. The reason tells the operator to read the state
// of the unit. OpenDustpan never repeats a change. Otherwise ev stands.
// After a takeover, the new claim runs the phase again from its first
// step, on a fresh checkout.
func AfterLostClaim(steps []Step, records []StepRecord, ev Event) (Event, string) {
	for i := range records {
		r := &records[i]

		s, ok := stepNamed(steps, r.Name)
		if !ok || !s.ChangesResources {
			continue
		}

		if r.FinishedAt.IsZero() {
			return EventPhaseFailed, fmt.Sprintf("the executor stopped during step %q, which can change "+
				"resources: read the state of the unit before you start a new job", s.Name)
		}

		return EventPhaseFailed, fmt.Sprintf("the executor stopped after step %q, which can change "+
			"resources, and before the end of the phase: read the state of the unit before you start a new job",
			s.Name)
	}

	return ev, ""
}

// CurrentPhaseChangeBegan reports whether a claim of the current phase of j began a change:
// a step that changes resources, or the commit of a deliver phase. The steps of
// a deliver phase are not in the spec, so it reads their records by name.
func (j *Job) CurrentPhaseChangeBegan() bool {
	if j.Current < 0 || j.Current >= len(j.Phases) {
		return false
	}

	p := &j.Phases[j.Current]
	if p.Kind == PhaseDeliver && (j.Delivery != nil || slices.ContainsFunc(p.Steps, func(r StepRecord) bool {
		return r.Name == WriteBackStepCommit
	})) {
		return true
	}

	ev, _ := AfterLostClaim(j.Spec.Steps, p.Steps, EventClaim)

	return ev != EventClaim
}

// CanRunHeldAgain reports whether the current phase of j waits after a claim that
// a freeze or a manual lock stopped, and no claim of it began a change. Only such
// a phase that changes may dispatch after a claim.
func (j *Job) CanRunHeldAgain() bool {
	if j.Current < 0 || j.Current >= len(j.Phases) {
		return false
	}

	p := &j.Phases[j.Current]

	return p.HeldToken > 0 && p.FinishedAt.IsZero() && !j.CurrentPhaseChangeBegan()
}

// ChangeBegan reports whether a phase of j up to the current one can have changed
// something. It reads only the step records of the server, and never what an executor says
// about its end. It fails closed: beside a recorded change, a phase other than a plan
// phase with no record of a step and a job with no current phase count as a change. So a
// deliver phase always counts.
func (j *Job) ChangeBegan() bool {
	if j.Current < 0 || j.Current >= len(j.Phases) {
		return true
	}

	if _, ok := j.recordedChange(); ok {
		return true
	}

	return slices.ContainsFunc(j.Phases[:j.Current+1], func(p Phase) bool {
		// An executor said that this phase ended, so a phase that can change resources or
		// deliver a commit has a record of its first step. With no record, nobody knows
		// what ran. A deliver phase counts also with a record.
		return p.Kind == PhaseDeliver || p.Kind != PhasePlan && len(p.Steps) == 0
	})
}

// recordedChange returns the first recorded step of j that can have changed something, and
// false when no record tells of one. A step that changes resources counts, and each step of
// a deliver phase, a step that the job does not have, a recorded delivery and a direct push
// that began. The commit of a review request does not count: it is only on the branch of the
// job, and the cleanup of an ended job handles that branch (NeedsAbandon). The open of the
// review request counts, because a person can merge it at once. The commit of a direct push
// that made no commit does not count (NoPush).
func (j *Job) recordedChange() (string, bool) {
	if j.Delivery != nil || j.pushUnknown() {
		return WriteBackStepCommit, true
	}

	for i := range j.Phases[:min(max(j.Current+1, 0), len(j.Phases))] {
		p := &j.Phases[i]

		for k := range p.Steps {
			name := p.Steps[k].Name
			if p.Kind == PhaseDeliver && (j.ownBranchStep(name) || j.NoPush != nil && name == WriteBackStepCommit) {
				continue
			}

			if s, ok := stepNamed(j.Spec.Steps, name); !ok || s.ChangesResources || p.Kind == PhaseDeliver {
				return name, true
			}
		}
	}

	return "", false
}

// ownBranchStep reports whether name is the commit of a review request, which is only on the
// branch of the job. A direct push writes the branch of a person. With no intent the
// cleanup does not know the branch, so the step counts as a change.
func (j *Job) ownBranchStep(name string) bool {
	return j.Spec.Delivery == DeliveryReviewRequest && j.Intent != nil && name == WriteBackStepCommit
}

// afterRelease returns the event of a phase of j whose claim ended with no end write and
// with no takeover, from the result ev and why of AfterLostClaim. A canceling job takes a
// stricter rule: its state canceled says that nothing changed, so a direct push that began and a
// step that the job does not have fail the phase too. A running job waits for the next
// claim, which looks for the commit. A recorded delivery is what happened, so the job then
// waits for the state version.
func (j *Job) afterRelease(ev Event, why string) (Event, string) {
	if ev == EventPhaseFailed || j.State != StateCanceling {
		return ev, why
	}

	if j.deliveredNow() {
		return EventDelivered, ""
	}

	if reason, ok := j.changeReason(); ok {
		return EventPhaseFailed, reason
	}

	return ev, why
}

// changeReason returns the reason of a job that ends with no executor that can tell of its
// change, and false when no record tells of a change (recordedChange).
func (j *Job) changeReason() (string, bool) {
	name, ok := j.recordedChange()
	if !ok {
		return "", false
	}

	if unknown := j.deliveryUnknown(); unknown != "" {
		return unknown, true
	}

	if j.Delivery != nil && j.Delivery.Delivery == DeliveryReviewRequest {
		return "canceled after the job recorded its review request. It is not known if the review request is merged. " +
			"Read the delivery and the cleanup of the job.", true
	}

	return fmt.Sprintf("the executor stopped after it began step %q, which can have made a "+
		"change: read the state of the unit and its repository before you start a new job", name), true
}

// Next returns the state of j after the event ev, with the errors of the function Next. It
// also reads the records of j. A settled delivery refuses a cancel with ErrDelivered.
// Otherwise, a cancel of a dispatched job whose earlier claim began a change ends the
// job failed, because no executor looks for that change any more. A Store calls it in
// the transaction of the change.
func (j *Job) Next(ev Event) (State, error) {
	to, err := Next(j.State, ev)
	if err != nil {
		return to, err
	}

	if j.State != StateDispatched || ev != EventCancel {
		return to, nil
	}

	// Defense in depth: the service checks the delivery before the write.
	// The store must also refuse a cancel of a commit already on the branch.
	if err := CheckCancel(j); err != nil {
		return "", err
	}

	if _, began := j.recordedChange(); began {
		return StateFailed, nil
	}

	return to, nil
}

// failedPhase returns the event and the reason of a phase of j that its executor reports
// as failed with message, which is untrusted text. A stopped tool reports a failure too. So a cancel before any
// change is what happened, and the job ends canceled. A recorded delivery is what happened
// too. The operation of a canceled phase does not keep the message.
func (j *Job) failedPhase(message string) (Event, string) {
	switch {
	case j.State != StateCanceling:
		return EventPhaseFailed, message
	case j.deliveredNow():
		return EventDelivered, ""
	case !j.ChangeBegan():
		return EventRelease, message
	}

	if unknown := j.deliveryUnknown(); unknown != "" {
		// The text to search for comes first, so a long message cannot cut it.
		return EventPhaseFailed, cutRunes(unknown+" The executor said: "+logText(message), audit.MaxReasonLen)
	}

	return EventPhaseFailed, message
}

// stepNamed returns the step called name, and false when steps has none.
func stepNamed(steps []Step, name string) (*Step, bool) {
	i := slices.IndexFunc(steps, func(s Step) bool { return s.Name == name })
	if i < 0 {
		return nil, false
	}

	return &steps[i], true
}

// ReasonRestored is the reason of a job that a restore ended, and of a job
// whose phase operation a restore lost.
const ReasonRestored = "a restore ended this job: it can have run after the backup, " +
	"so examine its stack or workspace, and for a write-back its branch in git, then start a new job"

// AfterOperationEnded returns the event that a reconcile schedule applies to
// the job of o. The Reconciler of the schedule job.reconcile calls it. o is a job that is
// dispatched, running or canceling while the durable operation of its current phase ended
// with no Finish, or does not exist (o.Missing, after a restore). Store.Orphans
// returns such jobs. The rule:
//   - Dispatched: EventPhaseFailed. No executor has the phase. An earlier one
//     can have given it back.
//   - Running: EventPhaseFailed, because its operation cannot run again.
//   - Canceling: EventPhaseFailed when AfterLostClaim or Job.afterRelease finds a change
//     that began under any claim. EventDelivered when the phase recorded its delivery.
//     Else EventRelease, which ends the job canceled.
//
// The reason is ReasonRestored for a missing operation, unless a change
// began. It is empty for EventDelivered, as for each other end after a delivery. When a
// direct push began and has no record, the reason also says that its commit can be on the
// branch. It returns ErrTransition for a job in another state.
func AfterOperationEnded(o *Orphan) (Event, string, error) {
	j := &o.Job

	reason := "the operation of the phase ended before the phase did"
	if o.Missing {
		reason = ReasonRestored
	}

	if j.State == StateDispatched {
		return EventPhaseFailed, j.withPush(reason), nil
	}

	if j.State != StateRunning && j.State != StateCanceling {
		return "", "", fmt.Errorf("%w: job %s is %s", ErrTransition, j.ID, j.State)
	}

	var records []StepRecord
	if j.Current < len(j.Phases) {
		records = j.Phases[j.Current].Steps
	}

	ev, why := j.afterRelease(AfterLostClaim(j.Spec.Steps, records, EventRelease))
	switch {
	case ev == EventPhaseFailed:
		return ev, j.withPush(why), nil
	case ev == EventDelivered:
		return ev, "", nil
	case j.State == StateCanceling:
		return EventRelease, reason, nil
	default:
		return EventPhaseFailed, j.withPush(reason), nil
	}
}

// CheckCancel returns the error of a cancel of j: ErrFinished for a job
// that ended, and ErrDelivered for a write-back job whose change is in git
// for good. Such a job stays, and waits for its state version, so that
// the job never hides what happened. It returns nil when a cancel is
// allowed.
func CheckCancel(j *Job) error {
	switch {
	case j.State.Terminal():
		return fmt.Errorf("%w: job %s is %s", ErrFinished, j.ID, j.State)
	case j.Delivery.Settled():
		return fmt.Errorf("%w: job %s", ErrDelivered, j.ID)
	default:
		return nil
	}
}

// PassedApply reports whether the current phase of j passed the apply decision:
// it is the apply phase or a phase after it. A job with no apply phase never
// passes. A job whose current phase is out of range does not pass either.
func (j *Job) PassedApply() bool {
	if j.Current < 0 || j.Current >= len(j.Phases) {
		return false
	}

	return slices.ContainsFunc(j.Phases[:j.Current+1], func(p Phase) bool { return p.Kind == PhaseApply })
}

// ApplyStepRuns reports whether j is in its apply phase and a step of the latest claim that
// recorded a step did not end. An open step of an earlier claim does not count after a later
// claim recorded a step. The job does not hold the token of its live claim. So between a
// takeover and the first step of the new claim, the open step of the lost claim still counts,
// and the caller must check the claim itself, as the job token service does. It fails
// closed: with no current phase and with no record, no step runs.
func (j *Job) ApplyStepRuns() bool {
	if j.Current < 0 || j.Current >= len(j.Phases) || j.Phases[j.Current].Kind != PhaseApply {
		return false
	}

	steps := j.Phases[j.Current].Steps

	var last int64
	for i := range steps {
		last = max(last, steps[i].Token)
	}

	return slices.ContainsFunc(steps, func(s StepRecord) bool {
		return s.Token == last && !s.StartedAt.IsZero() && s.FinishedAt.IsZero()
	})
}

// HasApplyPhase reports whether j has an apply phase, in the past, now or later. A
// job that only plans, for example a drift check, has none.
func (j *Job) HasApplyPhase() bool {
	return slices.ContainsFunc(j.Phases, func(p Phase) bool { return p.Kind == PhaseApply })
}
