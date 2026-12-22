package errcode

// The codes of the area. A code is never removed and never changes its
// meaning.
const (
	// ChangeOrderAgentDenied means that an agent asked for a change order write that only a person or a service can do.
	ChangeOrderAgentDenied = "changeorder.agent-denied"
	// ChangeOrderApplying means that the change order is applying, so it cannot change now.
	ChangeOrderApplying = "changeorder.applying"
	// ChangeOrderConflict means that the change order changed since the caller read it.
	ChangeOrderConflict = "changeorder.conflict"
	// ChangeOrderFinished means that the change order is in a terminal state.
	ChangeOrderFinished = "changeorder.finished"
	// ChangeOrderInvalid means that a field of the request is not valid. The message names the first bad field.
	ChangeOrderInvalid = "changeorder.invalid"
	// ChangeOrderLimit means that the namespace or a unit has the most open change orders.
	ChangeOrderLimit = "changeorder.limit"
	// ChangeOrderNotAuthor means that the caller is not an author of the change order.
	ChangeOrderNotAuthor = "changeorder.not-author"
	// ChangeOrderNotFound means that the change order does not exist, or that the caller cannot read a unit of it.
	ChangeOrderNotFound = "changeorder.not-found"
	// ChangeOrderReasonRequired means that a close has no reason.
	ChangeOrderReasonRequired = "changeorder.reason-required"
	// ChangeOrderTransition means that the change order cannot do this in its current state.
	ChangeOrderTransition = "changeorder.transition"
)

// changeOrderSpecs are the codes of the change orders.
func changeOrderSpecs() []Spec {
	return []Spec{
		{
			Code:    ChangeOrderAgentDenied,
			Meaning: "an agent asked for a change order write that only a person or a service can do",
			Args:    nil,
		},
		{Code: ChangeOrderApplying, Meaning: "the change order is applying, so it cannot change now", Args: nil},
		{Code: ChangeOrderConflict, Meaning: "the change order changed since the caller read it", Args: nil},
		{Code: ChangeOrderFinished, Meaning: "the change order is in a terminal state", Args: nil},
		{
			Code:    ChangeOrderInvalid,
			Meaning: "a field of the request is not valid; the message names the first bad field",
			Args:    nil,
		},
		{Code: ChangeOrderLimit, Meaning: "the namespace or a unit has the most open change orders", Args: nil},
		{Code: ChangeOrderNotAuthor, Meaning: "the caller is not an author of the change order", Args: nil},
		{
			Code:    ChangeOrderNotFound,
			Meaning: "the change order does not exist, or the caller cannot read a unit of it",
			Args:    nil,
		},
		{Code: ChangeOrderReasonRequired, Meaning: "a close has no reason", Args: nil},
		{Code: ChangeOrderTransition, Meaning: "the change order cannot do this in its current state", Args: nil},
	}
}
