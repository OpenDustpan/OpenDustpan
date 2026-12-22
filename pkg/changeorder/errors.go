package changeorder

import "errors"

// The sentinel errors of change orders. Each adapter translates its own
// errors into these, and the HTTP adapter maps each one to one status code
// and one error code.
var (
	// ErrInvalid reports a bad field, a bad filter or a bad stored row. The
	// message names the first bad field.
	ErrInvalid = errors.New("change order is not valid")
	// ErrNotFound reports a change order that does not exist, or that the
	// caller cannot see.
	ErrNotFound = errors.New("change order not found")
	// ErrConflict reports a write with a version that is not the stored
	// version.
	ErrConflict = errors.New("change order changed since it was read")
	// ErrTransition reports an event that the table of transitions does not
	// allow in the current state.
	ErrTransition = errors.New("change order cannot do this in its current state")
	// ErrFinished reports an event on a change order in a terminal state.
	ErrFinished = errors.New("change order is finished")
	// ErrApplying reports an attach, a close or a reject on a change order
	// whose apply jobs run.
	ErrApplying = errors.New("change order is applying")
	// ErrLimit reports a create above the limit of open change orders of a
	// namespace or of a unit.
	ErrLimit = errors.New("change order limit reached")
	// ErrReasonRequired reports a close with no reason.
	ErrReasonRequired = errors.New("change order close needs a reason")
	// ErrNotAuthor reports a write that only an author can do, by a
	// principal that is not an author.
	ErrNotAuthor = errors.New("principal is not an author of the change order")
	// ErrAgentDenied reports a method that an agent cannot do.
	ErrAgentDenied = errors.New("agent cannot do this on a change order")
)
