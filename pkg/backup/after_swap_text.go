package backup

import (
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/durable"
)

const (
	// AfterSwapText is the part of the error text of a restore that failed
	// after its swap, before it checked each blob that the restored data names.
	// A client reads it to choose its help.
	AfterSwapText = "the database is restored, and blobs that it names can be missing"

	// AfterSwapCommand starts the command that ends such an error text. The
	// server does not know its own address, so a client adds the address here.
	AfterSwapCommand = "run opendustpan restore --backup "
)

// AfterSwapErrorText returns the error text of a restore of the backup restored
// that cause ended after its swap: the stable text of cause, the state of the
// data, and the next step. Before is the backup that the restore made of the
// data from before it. The text says the state for each cause, so a new error
// of the step cannot leave it out.
func AfterSwapErrorText(restored, before ID, cause error) string {
	state := stableRestoreText(cause) + ": " + AfterSwapText + ": "

	if differs, ok := errors.AsType[*LiveBlobDiffersError](cause); ok && differs != nil {
		// The backup is good, and the restored data names the bytes of the
		// backup. A restore of any backup stops at the live blob until then.
		return state + "put the bytes of the backup at the key of this live blob, then " +
			AfterSwapCommand + restored.String() + " again"
	}

	if changedTargetError(cause) {
		return state + "make sure that nobody else can write to the backup target, then " + restoreBefore(before)
	}

	if permanentRestoreError(cause) {
		return state + "find the cause in the server log, then " + restoreBefore(before)
	}

	return state + "find the cause in the server log, then " + AfterSwapCommand + restored.String() + " again"
}

// restoreBefore is the command that brings back the data from before a restore.
func restoreBefore(before ID) string {
	return AfterSwapCommand + before.String() + " to restore the data from before this restore"
}

// changedTargetError reports whether cause can come from a backup target that
// somebody changed: the manifest or an object of the backup is not the one that
// the restore checked before.
func changedTargetError(cause error) bool {
	return errors.Is(cause, ErrCorrupt) || errors.Is(cause, ErrManifestKindInvalid) || errors.Is(cause, ErrProtectedKey)
}

// UnknownSwapText is the part of the error text of a restore whose swap gave
// an error, when the server could not read whether the swap committed.
const UnknownSwapText = "the server could not read whether the database is restored"

// unknownSwapErrorText returns the error text of a restore that cause ended
// while the state of its swap is not known. The command is right in both
// states: the backup from before the restore has the data of before it.
func unknownSwapErrorText(before ID, cause error) string {
	return stableRestoreText(cause) + ": " + UnknownSwapText + ": find the cause in the server log, then " +
		restoreBefore(before)
}

// The first part of the error text of a restore that swapped and whose
// operation ended with no end write.
const (
	stoppedAfterSwapText  = "restore stopped with no end"
	canceledAfterSwapText = "restore canceled"
)

// EndedRestoreText returns the error text of the row of a restore whose
// operation op ended canceled or failed with no end write, and false while op
// has not ended so. The swap record of op chooses the text: after the swap, the
// text says that the database is restored and names the backup from before the
// restore. It returns ErrCorrupt for a state that this version does not know.
//
// A record of the after-apply step does not change the text: a failure records
// that step too, with its audit entries. So the text says that blobs can be
// missing also when the check of the blobs passed.
func EndedRestoreText(op durable.Operation) (string, bool, error) {
	var before, after string

	switch op.State {
	case durable.StateCanceled:
		before, after = RestoreCanceledText, canceledAfterSwapText
	case durable.StateFailed:
		before, after = RestoreStoppedText, stoppedAfterSwapText
	case durable.StatePending, durable.StateRunning, durable.StateSucceeded:
		return "", false, nil
	default:
		return "", false, fmt.Errorf(
			"operation %s of a restore has the unknown state %q: %w", op.ID, op.State, ErrCorrupt,
		)
	}

	in, inputErr := readRestoreInput(op)

	// A check changes no data, but it records each step too.
	if _, swapped := op.Step(RestoreStepSwap); !swapped || (inputErr == nil && in.CheckOnly) {
		return before, true, nil
	}

	after += ": " + AfterSwapText + ": find the cause in the server log"

	// An input that does not decode names no backup. The row still says what
	// happened to the database.
	if inputErr == nil {
		after += ", then " + restoreBefore(in.PreBackupID)
	}

	return after, true, nil
}
