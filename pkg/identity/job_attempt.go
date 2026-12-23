package identity

import (
	"strconv"
	"unique"
)

// hiddenAttempt is the text that a print of a JobAttempt shows.
const hiddenAttempt = "[hidden]"

// JobAttempt names one attempt of one phase of a job: the durable operation of
// the phase and the claim token of the runner that took it. A runner that takes
// the phase over has a higher claim token, so its attempt has another name. The
// zero value names no attempt. Compare two values with ==, after Known.
//
// The name holds the claim, so no print, log or JSON of a JobAttempt, or of a value
// that holds one, shows it. Only Reveal returns it.
type JobAttempt struct {
	name unique.Handle[string]
}

// NewJobAttempt returns the attempt of the claim token on the operation. An empty
// operation or a token below 1 names no attempt.
func NewJobAttempt(operation string, token int64) JobAttempt {
	if operation == "" || token < 1 {
		return StoredJobAttempt("")
	}

	return StoredJobAttempt(operation + "/" + strconv.FormatInt(token, 10))
}

// StoredJobAttempt returns the attempt that Reveal gave as name. A store calls it
// with the value of its row. The empty name names no attempt.
func StoredJobAttempt(name string) JobAttempt {
	var a JobAttempt

	if name != "" {
		a.name = unique.Make(name)
	}

	return a
}

// Known reports whether a names an attempt.
func (a JobAttempt) Known() bool {
	var none JobAttempt

	return a != none
}

// Reveal returns the name of the attempt for the row of a store, or the empty string
// for no attempt. Do not put it into a log, an error or an answer.
func (a JobAttempt) Reveal() string {
	if !a.Known() {
		return ""
	}

	return a.name.Value()
}

// String returns a fixed text, so that a print does not show the name.
func (a JobAttempt) String() string {
	if !a.Known() {
		return ""
	}

	return hiddenAttempt
}
