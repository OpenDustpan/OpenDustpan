package backup

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/blob"
)

// errTargetBusy is an error of the target that a retry can fix.
var errTargetBusy = errors.New("the target does not answer")

// TestAfterSwapNamesTheStateAndTheCommand proves the row text of a refusal of
// the backup after the swap, and that such a refusal ends the restore. An
// error of the target stays as it is, so that the step tries again.
func TestAfterSwapNamesTheStateAndTheCommand(t *testing.T) {
	t.Parallel()

	in := restoreInput{
		ID: "rst-aaa", BackupID: "bkp-aaa", PreBackupID: "bkp-before", CheckOnly: false, Force: false,
		RequestedBy: "tester", KeepAccessTables: false,
	}

	key, err := blob.ParseKey("blobs/namespaces/ns-a/x")
	if err != nil {
		t.Fatalf("parse the key: %v", err)
	}

	for name, cause := range map[string]error{
		"corrupt": fmt.Errorf("detail of the driver: %w", ErrCorrupt),
		"missing": fmt.Errorf("detail of the driver: %w", &MissingObjectError{Key: key}),
	} {
		got := afterSwap(in, cause)
		if !permanentRestoreError(got) {
			t.Errorf("%s: the refusal is not permanent, want the restore to end", name)
		}

		text := sanitizeRestoreError(fmt.Errorf("check restore: %w", got))
		want := sanitizeRestoreError(cause) + ": " + AfterSwapText + ": run opendustpan restore --backup bkp-before "

		if !strings.HasPrefix(text, want) || strings.Contains(text, "driver") {
			t.Errorf("%s: row text = %q, want the start %q and no driver text", name, text, want)
		}
	}

	busy := errTargetBusy
	if got := afterSwap(in, busy); got == nil || !errors.Is(got, busy) || permanentRestoreError(got) ||
		strings.Contains(got.Error(), AfterSwapText) {
		t.Errorf("afterSwap(%v) = %v, want the error as it is", busy, got)
	}

	if got := afterSwap(in, nil); got != nil {
		t.Errorf("afterSwap(nil) = %v, want nil", got)
	}
}
