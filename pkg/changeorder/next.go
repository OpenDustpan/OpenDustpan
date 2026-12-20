package changeorder

import (
	"fmt"
	"slices"
)

// State is the state of a change order.
type State string

// The states of a change order. Applied, closed and expired are terminal.
const (
	StatePlanning         State = "planning"
	StatePlanFailed       State = "plan-failed"
	StateInReview         State = "in-review"
	StateApproved         State = "approved"
	StateApplying         State = "applying"
	StatePartiallyApplied State = "partially-applied"
	StateApplied          State = "applied"
	StateClosed           State = "closed"
	StateExpired          State = "expired"
)

// States returns each state, in a new slice.
func States() []State {
	return []State{
		StatePlanning, StatePlanFailed, StateInReview, StateApproved, StateApplying,
		StatePartiallyApplied, StateApplied, StateClosed, StateExpired,
	}
}

// Known reports whether s is one of States. The comparison is exact.
func (s State) Known() bool {
	return slices.Contains(States(), s)
}

// Terminal reports whether s is applied, closed or expired. No event leaves
// a terminal state.
func (s State) Terminal() bool {
	return s == StateApplied || s == StateClosed || s == StateExpired
}

// ParseState returns s as a State, or an error that wraps ErrInvalid.
func ParseState(s string) (State, error) {
	st := State(s)
	if !st.Known() {
		return "", fmt.Errorf("%w: state %q is not known", ErrInvalid, s)
	}

	return st, nil
}

// Event is a thing that happens to a change order and can change its state.
type Event string

// The events of a change order.
const (
	EventPlansReady            Event = "plans-ready"
	EventPlanFailed            Event = "plan-failed"
	EventAttach                Event = "attach"
	EventRequirementsMet       Event = "requirements-met"
	EventThreadOpened          Event = "thread-opened"
	EventSignatureVoid         Event = "signature-void"
	EventApply                 Event = "apply"
	EventJobsEndedAllSucceeded Event = "jobs-ended-all-succeeded"
	EventJobsEndedSomeFailed   Event = "jobs-ended-some-failed"
	EventRejectAndClose        Event = "reject-and-close"
	EventClose                 Event = "close"
	EventExpire                Event = "expire"
)

// Events returns each event, in a new slice.
func Events() []Event {
	return []Event{
		EventPlansReady, EventPlanFailed, EventAttach, EventRequirementsMet,
		EventThreadOpened, EventSignatureVoid, EventApply, EventJobsEndedAllSucceeded,
		EventJobsEndedSomeFailed, EventRejectAndClose, EventClose, EventExpire,
	}
}

// Known reports whether e is one of Events. The comparison is exact.
func (e Event) Known() bool {
	return slices.Contains(Events(), e)
}

// transitions returns the one table of transitions. A pair that it does not
// hold is not allowed. A function keeps the table read only.
func transitions() map[State]map[Event]State {
	return map[State]map[Event]State{
		StatePlanning: {
			EventPlansReady:     StateInReview,
			EventPlanFailed:     StatePlanFailed,
			EventAttach:         StatePlanning,
			EventThreadOpened:   StatePlanning,
			EventRejectAndClose: StateClosed,
			EventClose:          StateClosed,
			EventExpire:         StateExpired,
		},
		StatePlanFailed: {
			EventAttach:         StatePlanning,
			EventThreadOpened:   StatePlanFailed,
			EventRejectAndClose: StateClosed,
			EventClose:          StateClosed,
			EventExpire:         StateExpired,
		},
		StateInReview: {
			EventAttach:          StatePlanning,
			EventRequirementsMet: StateApproved,
			EventThreadOpened:    StateInReview,
			EventSignatureVoid:   StateInReview,
			EventRejectAndClose:  StateClosed,
			EventClose:           StateClosed,
			EventExpire:          StateExpired,
		},
		StateApproved: {
			EventThreadOpened:   StateInReview,
			EventSignatureVoid:  StateInReview,
			EventAttach:         StatePlanning,
			EventApply:          StateApplying,
			EventRejectAndClose: StateClosed,
			EventClose:          StateClosed,
			EventExpire:         StateExpired,
		},
		StateApplying: {
			EventThreadOpened:          StateApplying,
			EventJobsEndedAllSucceeded: StateApplied,
			EventJobsEndedSomeFailed:   StatePartiallyApplied,
		},
		StatePartiallyApplied: {
			EventThreadOpened:   StatePartiallyApplied,
			EventAttach:         StatePlanning,
			EventRejectAndClose: StateClosed,
			EventClose:          StateClosed,
			EventExpire:         StateExpired,
		},
	}
}

// Next returns the state that follows from after the event e. It is the
// only place that decides a transition. An unknown state or event, or a
// pair that the table does not hold, gives ErrTransition. Each event on a
// terminal state gives ErrFinished. An attach, a close or a reject on a
// change order in applying gives ErrApplying.
func Next(from State, e Event) (State, error) {
	if !from.Known() {
		return "", fmt.Errorf("%w: state %q is not known", ErrTransition, from)
	}

	if !e.Known() {
		return "", fmt.Errorf("%w: event %q is not known", ErrTransition, e)
	}

	if from.Terminal() {
		return "", fmt.Errorf("%w: event %q on state %q", ErrFinished, e, from)
	}

	if from == StateApplying && (e == EventAttach || e == EventClose || e == EventRejectAndClose) {
		return "", fmt.Errorf("%w: event %q", ErrApplying, e)
	}

	to, ok := transitions()[from][e]
	if !ok {
		return "", fmt.Errorf("%w: event %q on state %q", ErrTransition, e, from)
	}

	return to, nil
}

// Next returns the state that follows from s after the event e, as the
// package function Next does.
func (s State) Next(e Event) (State, error) {
	return Next(s, e)
}
