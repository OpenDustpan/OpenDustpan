// Package plansummary holds the summary of a stored plan of a job, in the same words
// for each tool, and the ports that make it.
package plansummary

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
)

// The errors of a PlanReader and a PlanRevealer. No error holds a part of the
// plan, because the text of a plan can hold a secret.
var (
	// ErrPlanFormat reports a stored plan that the reader cannot read
	// completely: it is not a plan of the tool, it has a format that the
	// reader does not know, or the tool ended with an error.
	ErrPlanFormat = errors.New("the stored plan is not one that the server can read")
	// ErrPlanTooLarge reports a stored plan above a limit of the reader.
	ErrPlanTooLarge = errors.New("the stored plan is too large to show")
)

// MaxSummaryChanges is the most resource changes of one summary.
const MaxSummaryChanges = 100_000

// ChangeKind is what a plan does to one resource, in the same words for each
// tool.
type ChangeKind string

// The kinds of a resource change.
const (
	ChangeCreate  ChangeKind = "create"
	ChangeUpdate  ChangeKind = "update"
	ChangeReplace ChangeKind = "replace"
	ChangeDelete  ChangeKind = "delete"
	ChangeRead    ChangeKind = "read"
	// ChangeForget removes the resource from the state and keeps the real
	// resource.
	ChangeForget ChangeKind = "forget"
	// ChangeMove gives the resource a new address in the state.
	ChangeMove ChangeKind = "move"
	// ChangeImport takes an existing real resource into the state.
	ChangeImport ChangeKind = "import"
	// ChangeUnknown is an action of the tool that no other kind covers.
	ChangeUnknown ChangeKind = "unknown"
)

// ChangeKinds returns each kind, in the order in which a person reads the
// counts.
func ChangeKinds() []ChangeKind {
	return []ChangeKind{
		ChangeCreate, ChangeUpdate, ChangeReplace, ChangeDelete, ChangeRead,
		ChangeForget, ChangeMove, ChangeImport, ChangeUnknown,
	}
}

// ReplaceOrder is the order of the two halves of a replacement. It is empty
// when the plan does not give the order.
type ReplaceOrder string

// The orders of a replacement.
const (
	ReplaceCreateFirst ReplaceOrder = "create-first"
	ReplaceDeleteFirst ReplaceOrder = "delete-first"
)

// ValueState says what a PlanValue holds.
type ValueState string

// The states of a value.
const (
	// ValueMasked is a value that the reader does not show.
	ValueMasked ValueState = "masked"
	// ValueShown is a value that the reader shows.
	ValueShown ValueState = "value"
	// ValueUnknown is a value that the plan leaves open until the apply.
	ValueUnknown ValueState = "unknown"
	// ValueAbsent is a side of a change that has no value.
	ValueAbsent ValueState = "absent"
	// ValueOmitted is a value that is too long to show.
	ValueOmitted ValueState = "omitted"
)

// MaskReason says why a value is masked.
type MaskReason string

// The reasons of a mask.
const (
	// MaskSensitive is a value that the tool marks as sensitive, or a value
	// that is equal to one.
	MaskSensitive MaskReason = "sensitive"
	// MaskUnclassified is a value for which the reader cannot tell whether it
	// is sensitive.
	MaskUnclassified MaskReason = "unclassified"
	// MaskNotStored is a sensitive value that the tool did not write in the
	// plan. No read can show it.
	MaskNotStored MaskReason = "not-stored"
)

// PlanValue is one side of a value of a plan. Its fields are not exported, so
// only the constructors make one, and a masked value has no field that holds
// its content. The zero value is masked with the reason MaskUnclassified.
type PlanValue struct {
	state  ValueState
	reason MaskReason
	text   json.RawMessage
	size   int
	// hiddenPart is true for an unknown value of which the plan holds a part
	// that the reader does not show.
	hiddenPart bool
}

// MaskedValue returns a masked value. It takes no content, so a masked value
// cannot give its content to a log, an error or an answer.
func MaskedValue(reason MaskReason) PlanValue {
	return PlanValue{state: ValueMasked, reason: reason, text: nil, size: 0, hiddenPart: false}
}

// ShownValue returns a value that a person can read. It masks a text that is
// not one JSON value.
func ShownValue(text json.RawMessage) PlanValue {
	if !json.Valid(text) {
		return MaskedValue(MaskUnclassified)
	}

	return PlanValue{state: ValueShown, reason: "", text: bytes.Clone(text), size: 0, hiddenPart: false}
}

// UnknownValue returns a value that the plan leaves open until the apply.
// hiddenPart says that the plan holds a part of the value that is not null. It
// takes no content.
func UnknownValue(hiddenPart bool) PlanValue {
	return PlanValue{state: ValueUnknown, reason: "", text: nil, size: 0, hiddenPart: hiddenPart}
}

// MaskedUnknownValue returns a value that the plan leaves open until the apply
// and that the reader masks for reason. hiddenPart says that the plan holds a
// part of the value that is not null. Like MaskedValue, it takes no content.
func MaskedUnknownValue(reason MaskReason, hiddenPart bool) PlanValue {
	return PlanValue{state: ValueUnknown, reason: reason, text: nil, size: 0, hiddenPart: hiddenPart}
}

// AbsentValue returns the side of a change that has no value.
func AbsentValue() PlanValue {
	return PlanValue{state: ValueAbsent, reason: "", text: nil, size: 0, hiddenPart: false}
}

// OmittedValue returns a value of size bytes that is too long to show.
func OmittedValue(size int) PlanValue {
	return PlanValue{state: ValueOmitted, reason: "", text: nil, size: size, hiddenPart: false}
}

// State returns what v holds.
func (v PlanValue) State() ValueState {
	if v.state == "" {
		return ValueMasked
	}

	return v.state
}

// Reason returns why v is masked, or empty when v is not masked. An unknown
// value can be masked too.
func (v PlanValue) Reason() MaskReason {
	if v.State() == ValueMasked && v.reason == "" {
		return MaskUnclassified
	}

	return v.reason
}

// HiddenPart reports whether v is an unknown value of which the plan holds a
// part that the reader does not show.
func (v PlanValue) HiddenPart() bool {
	return v.hiddenPart
}

// JSON returns the JSON text of a shown value, or nil for each other state.
func (v PlanValue) JSON() json.RawMessage {
	return bytes.Clone(v.text)
}

// Len returns the length in bytes of the JSON text of a shown value, or 0 for
// each other state.
func (v PlanValue) Len() int {
	return len(v.text)
}

// Size returns the length in bytes of an omitted value, or 0 for each other
// state.
func (v PlanValue) Size() int {
	return v.size
}

// ValueChange is one value path of a resource change.
type ValueChange struct {
	// Path is the JSON pointer (RFC 6901) of the value in the resource. It is
	// empty for the whole resource. For Pulumi it starts at the state of the
	// resource, so an input has a path such as /inputs/length.
	Path   string
	Before PlanValue
	After  PlanValue
}

// ResourceChange is what a plan does to one resource.
type ResourceChange struct {
	// Address is the name that the tool gives the resource: the resource
	// address of OpenTofu, or the URN of Pulumi.
	Address string
	// Deposed is the key of an old copy of the resource that a failed
	// replacement left behind, or empty. The change is then about that copy,
	// and not about the live resource.
	Deposed string
	Type    string
	Kind    ChangeKind
	// Order is empty when Kind is not ChangeReplace.
	Order ReplaceOrder
	// MovedFrom is the previous address, or empty.
	MovedFrom string
	// Importing reports a change that also takes an existing real resource
	// into the state.
	Importing bool
	// ToolAction is the action word of the tool. It is set only when Kind is
	// ChangeUnknown. The word can say that nothing changes, when the values of
	// the plan say that something does.
	ToolAction string
	// Values holds the values that change, the unknown values first. The
	// reader limits it.
	Values []ValueChange
	// UnknownValues counts the unknown values of the change, also the ones
	// that Values does not hold.
	UnknownValues int
	// ValuesOmitted counts the values that change and that Values does not
	// hold.
	ValuesOmitted int
}

// NeedsAttention reports whether a person must look at c by itself. Only the
// kinds that add or change a resource, or read one, need no attention, so a
// kind that a later version adds needs attention.
func (c *ResourceChange) NeedsAttention() bool {
	calm := c.Kind == ChangeCreate || c.Kind == ChangeUpdate || c.Kind == ChangeRead

	return !calm || c.MovedFrom != "" || c.Importing
}

// UnitSummary is the readable form of one stored plan of one unit.
type UnitSummary struct {
	// Changes holds each resource change, the ones that need attention first.
	// A resource with no change is not in it.
	Changes []ResourceChange
	// Outputs counts the outputs that change. It is nil when the plan does not
	// tell.
	Outputs *int
	// Drift counts the resources that changed outside the tool. It is nil when
	// the plan does not tell.
	Drift *int
}

// PlanReader reads the readable part of a stored plan of one tool.
//
// The text of a plan comes from a runner. A reader treats it as hostile.
type PlanReader interface {
	// Tool returns the tool whose plans the reader reads.
	Tool() string
	// Summarize reads display to its end and returns its summary. It never
	// answers a value that the tool marks as sensitive, and it masks a value
	// that it cannot classify.
	//
	// It returns ErrPlanFormat, ErrPlanTooLarge, the error of ctx, or an error
	// that matches the error of display. It returns no part of a summary with
	// an error.
	Summarize(ctx context.Context, display io.Reader) (UnitSummary, error)
}

// PlanRevealer reads the readable part of a stored plan with the values that a
// PlanReader masks. It is a port of its own, so that code that holds a
// PlanReader cannot reveal a value. Its caller checks the permission and
// writes the audit entry first.
type PlanRevealer interface {
	// Tool returns the tool whose plans the revealer reads.
	Tool() string
	// Reveal does what PlanReader.Summarize does, and shows each value that
	// the plan holds. It returns the same errors.
	Reveal(ctx context.Context, display io.Reader) (UnitSummary, error)
}
