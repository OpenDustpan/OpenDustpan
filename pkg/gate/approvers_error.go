package gate

import "fmt"

// ApproversReason names why no one can meet an approver list.
type ApproversReason int

// The reasons of an ApproversError.
const (
	// ApproversGroupInvalid is a group name that is not a valid group name.
	ApproversGroupInvalid ApproversReason = iota + 1
	// ApproversGroupMissing is a group that does not exist.
	ApproversGroupMissing
	// ApproversUserInvalid is a user name that is not a name.
	ApproversUserInvalid
	// ApproversCountAbove is a count above the number of eligible approvers.
	ApproversCountAbove
	// ApproversUserMissing names a subject with no eligible principal.
	ApproversUserMissing
	// ApproversMachineMissing is a machine ID that no eligible principal has.
	ApproversMachineMissing
)

// ApproversError is the error of an approver list that no one can meet. It
// matches ErrApprovers with errors.Is. Count and People are set for
// ApproversCountAbove only. People includes eligible machines unless the
// requirement accepts only people.
type ApproversError struct {
	Reason ApproversReason
	Count  int64
	People int64
	detail string
}

// Error returns the text of ErrApprovers and the detail of the reason.
func (e *ApproversError) Error() string {
	return fmt.Sprintf("%s: %s", ErrApprovers.Error(), e.detail)
}

// Is matches ErrApprovers. An entry that names no eligible machine is
// also an invalid principal ID. Keep the specific reason for callers
// that must hide the result of the directory lookup.
func (e *ApproversError) Is(target error) bool {
	return target == ErrApprovers || (target == ErrInvalid && e.Reason == ApproversMachineMissing)
}

// newApproversError returns the error of reason with its detail text.
func newApproversError(reason ApproversReason, detail string) *ApproversError {
	return &ApproversError{Reason: reason, Count: 0, People: 0, detail: detail}
}
