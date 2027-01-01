package job

import (
	"fmt"
	"strings"
)

// State is the life-cycle state of a job.
type State string

// The states of a job. Succeeded, failed, canceled, rejected and expired
// are terminal.
const (
	// StateQueued: the job waits to dispatch its current phase. Wait tells
	// what holds it, if anything.
	StateQueued State = "queued"
	// StateAwaitingApproval: the gate of the current phase needs approvals.
	StateAwaitingApproval State = "awaiting-approval"
	// StateDispatched: the current phase is a durable operation that no
	// executor holds yet.
	StateDispatched State = "dispatched"
	// StateRunning: an executor holds the claim of the current phase.
	StateRunning State = "running"
	// StateCanceling: a cancel arrived while an executor held the claim.
	// The executor stops the phase at its next write.
	StateCanceling State = "canceling"
	// StateAwaitingState: a write-back job delivered its commit and waits
	// for the next state version of the unit.
	StateAwaitingState State = "awaiting-state"
	// StateSucceeded: every phase succeeded. A write-back job also saw the
	// state version that closes it.
	StateSucceeded State = "succeeded"
	// StateFailed: a phase failed, or its executor stopped during a step
	// that changes resources. A failure during a cancel also ends here when
	// a change began, so the job never hides that change.
	// The cancel of a job whose record nobody can read ends here too.
	StateFailed State = "failed"
	// StateCanceled: a principal canceled the job.
	StateCanceled State = "canceled"
	// StateRejected: an approver rejected the job, or a person closed its
	// review request without a merge.
	StateRejected State = "rejected"
	// StateExpired: the job waited longer than its limit for approval, for
	// a dispatch, or for the state version.
	StateExpired State = "expired"
	// StateBlocked: the server refused the claim of the job because it
	// overlaps an accepted claim. The job ends with no apply and no provider
	// call. Job.Reason names the blocking claim and the address.
	StateBlocked State = "blocked"
)

// States lists every state, in the order of the table above.
func States() []State {
	return []State{
		StateQueued, StateAwaitingApproval, StateDispatched, StateRunning, StateCanceling, StateAwaitingState,
		StateSucceeded, StateFailed, StateCanceled, StateRejected, StateExpired,
		StateBlocked,
	}
}

// Terminal reports whether s is an end state.
func (s State) Terminal() bool {
	return s == StateSucceeded || s == StateFailed || s == StateCanceled || s == StateRejected ||
		s == StateExpired || s == StateBlocked
}

// HoldsUnit reports whether a job in state s holds its unit for a change,
// when its current phase changes resources. A job that waits for approval
// or for a state version does not hold the unit: a hold of days would stop
// every other change.
func (s State) HoldsUnit() bool {
	return s == StateDispatched || s == StateRunning || s == StateCanceling
}

// live reports whether an executor holds, or is about to hold, the current
// phase of a job in state s: it is dispatched, running or canceling.
func (s State) live() bool {
	return s == StateDispatched || s == StateRunning || s == StateCanceling
}

// WaitReason tells why a queued job does not dispatch now, or why no executor
// claims a dispatched job now.
type WaitReason string

// The reasons that hold a job. WaitGitHostBudget and WaitGatesUnread hold a
// dispatched job, and each other one holds a queued job.
const (
	// WaitNone: nothing holds the job. The next dispatch takes it.
	WaitNone WaitReason = ""
	// WaitUnitBusy: another job holds the unit for a change.
	WaitUnitBusy WaitReason = "unit-busy"
	// WaitFrozen: a change freeze of the namespace is active and the job has
	// no break-glass.
	WaitFrozen WaitReason = "frozen"
	// WaitLocked: a manual lock covers the unit. A break-glass does not
	// pass it. The job keeps its queue timeout.
	WaitLocked WaitReason = "locked"
	// WaitChangeHold: a change hold stops the changes of the unit. A
	// break-glass does not pass it.
	WaitChangeHold WaitReason = "change-hold"
	// WaitApprovalDefaults: the reconcile cannot verify the approval
	// defaults of the unit before the dispatch of a phase that changes. The
	// job stays queued, and each later run reads the defaults again.
	WaitApprovalDefaults WaitReason = "approval-defaults"
	// WaitGitHostBudget: the deliver phase of a dispatched write-back job waits
	// for its share of the calls to the Git host. The executor gave the phase
	// back with Claimer.Postpone, and takes it again after the wait.
	WaitGitHostBudget WaitReason = "git-host-budget"

	// WaitPlanGates: the gates did not decide the stored plan, for example
	// because the server cannot evaluate them. The job stays queued, and each
	// later run asks the gates again.
	WaitPlanGates WaitReason = "plan-gates"

	// WaitGatesUnread: the server cannot read the enforced gates of the unit of a
	// dispatched job. No claim runs the phase, and a claim after the wait reads the
	// gates again.
	WaitGatesUnread WaitReason = "gates-unread"
)

// maxWaitsForLen is the longest holder that a wait can name.
const maxWaitsForLen = 128

// WaitHold is what keeps a queued job from its dispatch.
type WaitHold struct {
	// Reason is the wait reason.
	Reason WaitReason
	// For names what holds the job (Job.WaitsFor), or is empty when the server
	// does not know it.
	For string
}

// Validate returns ErrInvalid for a hold with no known wait reason, and for a
// holder that is not valid (ValidWaitsFor). The wait WaitPlanGates is not valid
// here: it has its own write, which checks the stored plan.
func (h WaitHold) Validate() error {
	switch h.Reason {
	case WaitUnitBusy, WaitFrozen, WaitLocked, WaitChangeHold, WaitApprovalDefaults:
	case WaitNone:
		return fmt.Errorf("%w: a wait needs a reason", ErrInvalid)
	case WaitGitHostBudget:
		return fmt.Errorf("%w: only a dispatched job waits for the calls to the Git host", ErrInvalid)
	case WaitGatesUnread:
		return fmt.Errorf("%w: only a dispatched job waits for its gates", ErrInvalid)
	case WaitPlanGates:
		return fmt.Errorf("%w: the wait for the plan gates has its own write", ErrInvalid)
	default:
		return fmt.Errorf("%w: unknown wait reason", ErrInvalid)
	}

	if !ValidWaitsFor(h.For) {
		return fmt.Errorf("%w: the holder of a wait is not valid", ErrInvalid)
	}

	return nil
}

// PlanHolder names what keeps a stored plan from the gates of a job with the wait
// WaitPlanGates (Job.WaitsFor). It is empty when a new evaluation can help.
type PlanHolder string

// The holders of a stored plan.
const (
	// PlanHolderNone: the gates gave no answer that lets the apply start.
	PlanHolderNone PlanHolder = ""
	// PlanHolderStarter: the gates cannot get the principal that started the job
	// (ErrPlanStarter).
	PlanHolderStarter PlanHolder = "starter"
	// PlanHolderCredential: the gates do not know the credential of the start
	// (ErrPlanCredential).
	PlanHolderCredential PlanHolder = "credential"
)

// Valid reports whether h is one of the holders.
func (h PlanHolder) Valid() bool {
	return h == PlanHolderNone || h == PlanHolderStarter || h == PlanHolderCredential
}

// HoldPlan sets the wait WaitPlanGates of j with the holder h, and reports
// whether that is news. An empty holder never replaces a known one, so a short
// fault of a store does not hide the cause.
func (j *Job) HoldPlan(h PlanHolder) bool {
	if j.Wait == WaitPlanGates && (h == PlanHolderNone || j.WaitsFor == string(h)) {
		return false
	}

	j.Wait, j.WaitsFor = WaitPlanGates, string(h)

	return true
}

// ValidWaitsFor reports whether id is empty or can name a holder: at most 128 ASCII letters,
// digits, '-' and '_'.
func ValidWaitsFor(id string) bool {
	return len(id) <= maxWaitsForLen && !strings.ContainsFunc(id, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_'
	})
}

// Event is something that happens to a job.
type Event string

// The events of a job.
const (
	// EventDispatch starts the durable operation of the current phase.
	EventDispatch Event = "dispatch"
	// EventNeedApproval: the gate of the current phase needs approvals.
	EventNeedApproval Event = "need-approval"
	// EventApproved: the gate got the approvals that it needs.
	EventApproved Event = "approved"
	// EventApprovalRecorded: the store recorded one approval, and the gate
	// of the current phase needs more. The job stays in awaiting-approval.
	// Only a job in awaiting-approval takes it.
	EventApprovalRecorded Event = "approval-recorded"
	// EventRejected: an approver rejected the job, or a person closed its
	// review request without a merge.
	EventRejected Event = "rejected"
	// EventClaim: an executor took the claim of the current phase. On a
	// running job it is a takeover: the same durable operation with a new
	// claim token. The phase then runs again from its first step.
	EventClaim Event = "claim"
	// EventRelease: the executor gave the phase back, and no claim of the
	// phase began a step that changes resources (AfterLostClaim). The
	// operation waits for the next claim.
	EventRelease Event = "release"
	// EventHold: a change freeze or a manual lock stops the claim of a phase
	// that changes. No step ran under that claim. The job goes back to queued,
	// and the phase dispatches again when the freeze or the lock ends.
	EventHold Event = "hold"
	// EventDefer: the server cannot decide about a claim now, for example because
	// a storage does not answer. No step ran under that claim. The phase stays
	// dispatched, and its operation runs again after a pause. The reason of the job
	// says why it waits.
	EventDefer Event = "defer"
	// EventReplan: the plan of the next apply phase is stale. The job goes
	// back to the plan phase, which plans again and asks for approval again.
	EventReplan Event = "replan"
	// EventMerged: the forge reported the merge of the review request of a
	// write-back job. When the store already knows a final state version
	// of the unit at or after the merge, it also applies
	// EventStateObserved in the same transaction (Job.ClosedBy).
	EventMerged Event = "merged"
	// EventPhaseDone: the current phase succeeded, and more phases follow. It is also the
	// end of the last phase of a canceling job when no change began (Job.ChangeBegan).
	EventPhaseDone Event = "phase-done"
	// EventLastPhaseDone: the last phase of a runner job succeeded.
	EventLastPhaseDone Event = "last-phase-done"
	// EventDelivered: the deliver phase of a write-back job made its commit,
	// or found it after a takeover. When the store already knows a final
	// state version of the unit at or after the delivery, it also applies
	// EventStateObserved in the same transaction (Job.ClosedBy).
	EventDelivered Event = "delivered"
	// EventPhaseFailed: the current phase failed, or its executor stopped
	// after it started a step that changes resources.
	EventPhaseFailed Event = "phase-failed"
	// EventCancel: a principal asked to cancel the job.
	EventCancel Event = "cancel"
	// EventStateObserved: the state version that closes a write-back job
	// arrived.
	EventStateObserved Event = "state-observed"
	// EventExpire: the job waited longer than its limit.
	EventExpire Event = "expire"
	// EventBlocked: the server refused the claim of the job because it
	// overlaps an accepted claim. A dispatched or running job takes it.
	EventBlocked Event = "blocked"
	// EventHeld: a claimer could not check a dispatched job, so it gave the phase
	// back before any executor ran it. The job records why it waits.
	EventHeld Event = "held"
)

// Events lists every event, in the order of the table above.
func Events() []Event {
	return []Event{
		EventDispatch,
		EventNeedApproval,
		EventApproved,
		EventApprovalRecorded,
		EventRejected,
		EventClaim,
		EventRelease,
		EventHold,
		EventDefer,
		EventReplan,
		EventPhaseDone,
		EventLastPhaseDone,
		EventDelivered,
		EventPhaseFailed,
		EventCancel,
		EventMerged,
		EventStateObserved,
		EventExpire,
		EventBlocked,
		EventHeld,
	}
}

// transitions is the whole state machine. A pair that is not in it is an
// error.
//
//nolint:gochecknoglobals // A fixed table, read only.
var transitions = map[State]map[Event]State{
	StateQueued: {
		EventDispatch:     StateDispatched,
		EventNeedApproval: StateAwaitingApproval,
		EventCancel:       StateCanceled,
		EventExpire:       StateExpired,
		// The plan of the next phase is stale: the job moves back to the
		// plan phase and stays queued.
		EventReplan: StateQueued,
		// The plan phase stored no plan, so the next phase cannot run and a
		// new plan phase would store none either. No claim and no durable
		// operation is open in this state.
		EventPhaseFailed: StateFailed,
	},
	StateAwaitingApproval: {
		// An approval goes back to queued, so that the freeze and the
		// one-change rule apply again before the dispatch.
		EventApproved: StateQueued,
		// One approval of several: the gate still needs more.
		EventApprovalRecorded: StateAwaitingApproval,
		EventRejected:         StateRejected,
		EventCancel:           StateCanceled,
		EventExpire:           StateExpired,
	},
	StateDispatched: {
		EventClaim: StateRunning,
		EventHold:  StateQueued,
		// The operation waits for its next try. The time in this state goes on, so
		// the dispatch timeout still ends the job.
		EventDefer: StateDispatched,
		// Job.Next gives StateFailed when an earlier claim began a change.
		EventCancel: StateCanceled,
		EventExpire: StateExpired,
		// The durable operation can end failed with no claim that the job
		// saw, for example at its limit of expired claims.
		EventPhaseFailed: StateFailed,
		// The server refused the claim of the job before any executor ran it.
		EventBlocked: StateBlocked,
		// No executor ran the phase: the job stays where it is.
		EventHeld: StateDispatched,
	},
	StateRunning: {
		// A takeover after a lost claim: the same operation, a new token.
		EventClaim:         StateRunning,
		EventRelease:       StateDispatched,
		EventHold:          StateQueued,
		EventDefer:         StateDispatched,
		EventPhaseDone:     StateQueued,
		EventLastPhaseDone: StateSucceeded,
		EventDelivered:     StateAwaitingState,
		EventPhaseFailed:   StateFailed,
		EventCancel:        StateCanceling,
		// The server refused the claim of the job while an executor held it.
		EventBlocked: StateBlocked,
	},
	StateCanceling: {
		// The executor gave the phase back and no claim of the phase began a
		// change, or it ended a phase that is not the last: the cancel wins.
		// A release after a change began is EventPhaseFailed instead
		// (AfterLostClaim), so it never ends canceled.
		EventRelease:   StateCanceled,
		EventPhaseDone: StateCanceled,
		// A change is never hidden behind the cancel. A failure before any
		// change is EventRelease instead (Job.ChangeBegan).
		EventPhaseFailed: StateFailed,
		// The last phase finished before the executor saw the cancel. The
		// change happened, so the job tells the truth. With no change, the
		// event is EventPhaseDone instead.
		EventLastPhaseDone: StateSucceeded,
		// A push cannot be undone. The job waits for the state version, as
		// without the cancel.
		EventDelivered: StateAwaitingState,
		// A second cancel changes nothing.
		EventCancel: StateCanceling,
	},
	StateAwaitingState: {
		EventMerged:        StateAwaitingState,
		EventStateObserved: StateSucceeded,
		EventRejected:      StateRejected,
		EventCancel:        StateCanceled,
		EventExpire:        StateExpired,
	},
}

// SetsReason reports whether the change from the state from to the state to with the event
// ev writes its reason to the job. A terminal state records why the job ended, and a
// replan records why the job plans again while it stays queued. A dispatch ends each wait,
// so the reason of the wait goes. A cancel of a running job records who canceled it. A job
// that then ends canceled keeps this reason: a later event does not know the person.
func SetsReason(from, to State, ev Event) bool {
	switch {
	case from == StateCanceling:
		// Awaiting-state too: the change happened, so the job does not keep the
		// reason of a cancel that came too late.
		return to != StateCanceling && to != StateCanceled
	case to == StateCanceling:
		return true
	default:
		return to.Terminal() || ev == EventReplan || ev == EventDispatch
	}
}

// Next returns the state of a job in the state from after the event ev. It returns an error
// that wraps ErrFinished for any event on a terminal state, and ErrTransition
// for an event that from does not allow. It knows no record of the job: a Store uses
// Job.Next.
func Next(from State, ev Event) (State, error) {
	if from.Terminal() {
		return from, fmt.Errorf("%w: %s on %s", ErrFinished, ev, from)
	}

	to, ok := transitions[from][ev]
	if !ok {
		return from, fmt.Errorf("%w: %s on %s", ErrTransition, ev, from)
	}

	return to, nil
}
