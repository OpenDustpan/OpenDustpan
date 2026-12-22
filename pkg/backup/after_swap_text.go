package backup

import (
	"errors"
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

	if permanentRestoreError(cause) {
		return state + "make sure that nobody else can write to the backup target, then " +
			AfterSwapCommand + before.String() + " to restore the data from before this restore"
	}

	return state + "find the cause in the server log, then " + AfterSwapCommand + restored.String() + " again"
}
