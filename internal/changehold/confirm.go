package changehold

// ConfirmResult is what a store reports when a signed result asks to end the
// hold of a phase in time.
type ConfirmResult string

// The results of ConfirmHold.
const (
	// ConfirmConfirmed is a hold that ended with the signed result.
	ConfirmConfirmed ConfirmResult = "confirmed"
	// ConfirmOpened is a hold that opened before, or that another path ended.
	// The caller changes nothing.
	ConfirmOpened ConfirmResult = "opened"
	// ConfirmMissing is a hold with no durable final state of the attempt.
	ConfirmMissing ConfirmResult = "missing"
	// ConfirmRefused is a hold whose last state write the server refused.
	ConfirmRefused ConfirmResult = "refused"
)

// NeedsOpening reports whether a result leaves the hold for a person, and the
// reason code of the opening it needs.
func (r ConfirmResult) NeedsOpening() (OpenCode, bool) {
	switch r {
	case ConfirmMissing:
		return OpenFinalStateMissing, true
	case ConfirmRefused:
		return OpenFinalStateRefused, true
	default:
		return "", false
	}
}
