package backup

import (
	"errors"
)

// AfterSwapText is the part of the error text of a restore that refused the
// backup after its swap. A client reads it to choose its help.
const AfterSwapText = "the database is restored, and blobs that it names can be missing"

// afterSwapError is a refusal of the backup after the swap of a restore. It
// wraps the refusal, so the restore ends as it does for that refusal.
type afterSwapError struct {
	cause error
	// pre is the backup of the live data before the restore.
	pre ID
}

// Error implements error.
func (e *afterSwapError) Error() string {
	return e.cause.Error() + ": " + AfterSwapText
}

// Unwrap returns the refusal.
func (e *afterSwapError) Unwrap() error {
	return e.cause
}

// text returns the text for the restore row: the stable text of the refusal,
// the state of the live data, and the command that brings back the data from
// before the restore.
func (e *afterSwapError) text() string {
	return sanitizeRestoreError(e.cause) + ": " + AfterSwapText + ": run opendustpan restore --backup " +
		e.pre.String() + " to restore the data from before this restore"
}

// afterSwap marks err as a refusal of the backup after the swap of the restore
// in. Every other error, for example a target that does not answer, returns
// as it is: the step tries again.
func afterSwap(in restoreInput, err error) error {
	missing, ok := errors.AsType[*MissingObjectError](err)
	if errors.Is(err, ErrCorrupt) || (ok && missing != nil) {
		return &afterSwapError{cause: err, pre: in.PreBackupID}
	}

	return err
}
