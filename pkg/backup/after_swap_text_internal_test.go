package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
)

// errTargetBusy is an error of the target that a retry can fix.
var errTargetBusy = errors.New("the target does not answer")

// TestEveryFailureAfterTheSwapNamesTheState proves that the row text of a
// failure between the swap and the end of the check of the blobs says that the
// database is restored, for each stored sentinel and for an error that the
// package does not know. Before the swap and after the check it does not.
func TestEveryFailureAfterTheSwapNamesTheState(t *testing.T) {
	t.Parallel()

	in := keyInput()
	in.PreBackupID = "bkp-before"

	step := func(name string) durable.StepRecord {
		return durable.StepRecord{Name: name, Result: json.RawMessage(`{}`), DoneAt: time.Time{}}
	}

	var before, swapped, checked durable.Operation

	swapped.Steps = []durable.StepRecord{step(RestoreStepSwap)}
	checked.Steps = []durable.StepRecord{step(RestoreStepSwap), step(RestoreStepAfterApply)}

	for _, cause := range append([]error{errTargetBusy}, storedRestoreSentinels...) {
		wrapped := fmt.Errorf("detail of the driver: %w", cause)

		text := failedRestoreText(swapped, in, wrapped)
		if !strings.HasPrefix(text, stableRestoreText(cause)+": "+AfterSwapText+": ") ||
			strings.Count(text, AfterSwapCommand) != 1 || strings.Contains(text, "driver") {
			t.Errorf("text of %v after the swap = %q, want the cause, the state and one command", cause, text)
		}

		for name, op := range map[string]durable.Operation{"before the swap": before, "after the check": checked} {
			if got := failedRestoreText(op, in, wrapped); got != stableRestoreText(cause) {
				t.Errorf("text of %v %s = %q, want %q", cause, name, got, stableRestoreText(cause))
			}
		}
	}
}

// TestAfterSwapErrorTextChoosesTheCommand proves the next step of each kind of
// failure after the swap.
func TestAfterSwapErrorTextChoosesTheCommand(t *testing.T) {
	t.Parallel()

	const (
		live   = "namespaces/ns-a/x"
		before = "make sure that nobody else can write to the backup target, then " + AfterSwapCommand + "bkp-before "
	)

	for name, tc := range map[string]struct {
		cause       error
		start, next string
	}{
		"changed manifest": {
			cause: &manifestChangedError{cause: ErrManifestKindInvalid, backup: "bkp-aaa"},
			start: "the manifest of backup bkp-aaa changed during the restore: backup data is corrupt: ", next: before,
		},
		"changed object": {
			cause: &objectDiffersError{detail: errTargetBusy, key: "blobs/" + live},
			start: `object "blobs/` + live + `" of the backup has other bytes than the manifest names: backup data is corrupt: `, next: before,
		},
		"missing object": {
			cause: &MissingObjectError{Key: "blobs/" + live},
			start: `backup is incomplete: object "blobs/` + live + `" is missing: backup data is corrupt: `, next: before,
		},
		"live blob": {
			cause: fmt.Errorf("%w: %w", &LiveBlobDiffersError{Key: live, Backup: "bkp-aaa"}, ErrCorrupt),
			start: `live blob "` + live + `" has other bytes than backup bkp-aaa, and the restore does not overwrite it: `,
			next:  "put the bytes of the backup at the key of this live blob, then " + AfterSwapCommand + "bkp-aaa again",
		},
		"target": {
			cause: errTargetBusy, start: "restore failed: ",
			next: "find the cause in the server log, then " + AfterSwapCommand + "bkp-aaa again",
		},
	} {
		got := AfterSwapErrorText("bkp-aaa", "bkp-before", fmt.Errorf("check: %w", tc.cause))
		if !strings.HasPrefix(got, tc.start+AfterSwapText+": "+tc.next) {
			t.Errorf("%s: text = %q, want the start %q", name, got, tc.start+AfterSwapText+": "+tc.next)
		}
	}
}

// TestChangedObjectTextRefusesAHostileKey proves that a key that is not valid
// does not get into the row text.
func TestChangedObjectTextRefusesAHostileKey(t *testing.T) {
	t.Parallel()

	for _, key := range []string{"", "a\nlevel=ERROR msg=forged", "../secrets/key", "Token", strings.Repeat("a", 600)} {
		for _, err := range []error{
			&LiveBlobDiffersError{Key: key, Backup: "bkp-aaa"},
			&objectDiffersError{detail: errTargetBusy, key: blob.Key(key)},
		} {
			if got := stableRestoreText(err); got != ErrCorrupt.Error() {
				t.Errorf("text of %T with the key %q = %q, want %q", err, key, got, ErrCorrupt)
			}
		}
	}

	long := strings.Repeat("a", 400)
	if got := stableRestoreText(&LiveBlobDiffersError{Key: long, Backup: "bkp-aaa"}); strings.Contains(got, long) {
		t.Errorf("text = %q, want the key cut", got)
	}
}
