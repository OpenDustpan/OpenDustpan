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

	var none, swapped, checked durable.Operation

	swapped.Steps = []durable.StepRecord{step(RestoreStepSwap)}
	checked.Steps = []durable.StepRecord{step(RestoreStepSwap), step(RestoreStepAfterApply)}

	for _, cause := range append([]error{errTargetBusy}, storedRestoreSentinels...) {
		wrapped := fmt.Errorf("detail of the driver: %w", cause)

		text := failedRestoreText(swapped, in, swapDone, wrapped)
		if !strings.HasPrefix(text, stableRestoreText(cause)+": "+AfterSwapText+": ") ||
			strings.Count(text, AfterSwapCommand) != 1 || strings.Contains(text, "driver") {
			t.Errorf("text of %v after the swap = %q, want the cause, the state and one command", cause, text)
		}

		if got := failedRestoreText(none, in, swapNotDone, wrapped); got != stableRestoreText(cause) {
			t.Errorf("text of %v before the swap = %q, want %q", cause, got, stableRestoreText(cause))
		}

		if got := failedRestoreText(checked, in, swapDone, wrapped); got != stableRestoreText(cause) {
			t.Errorf("text of %v after the check = %q, want %q", cause, got, stableRestoreText(cause))
		}

		// The zero value of the state is not known.
		var unknown swapState

		got := failedRestoreText(none, in, unknown, wrapped)
		if !strings.HasPrefix(got, stableRestoreText(cause)+": "+UnknownSwapText+": ") ||
			!strings.Contains(got, AfterSwapCommand+"bkp-before ") || strings.Contains(got, AfterSwapText) {
			t.Errorf("text of %v with an unknown swap = %q, want that the state is not known", cause, got)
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
		"not about the target": {
			cause: ErrDevStripIncomplete, start: stableRestoreText(ErrDevStripIncomplete) + ": ",
			next: "find the cause in the server log, then " + AfterSwapCommand + "bkp-before ",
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
}

// TestChangedObjectTextCutsTheKey proves that the row text holds at most the
// first 256 bytes of a key, and a key of 256 bytes in full.
//
// Removal test: remove truncateKey from changedObjectText or from
// LiveBlobDiffersError.
func TestChangedObjectTextCutsTheKey(t *testing.T) {
	t.Parallel()

	fits, long := strings.Repeat("a", 256), strings.Repeat("a", 257)

	for _, failure := range []func(key string) error{
		func(key string) error { return &LiveBlobDiffersError{Key: key, Backup: "bkp-aaa"} },
		func(key string) error { return &objectDiffersError{detail: errTargetBusy, key: blob.Key(key)} },
	} {
		if got := stableRestoreText(failure(fits)); !strings.Contains(got, `"`+fits+`"`) {
			t.Errorf("text = %q, want the key of 256 bytes in full", got)
		}

		got := stableRestoreText(failure(long))
		if strings.Contains(got, long) || !strings.Contains(got, `"`+fits+`..."`) {
			t.Errorf("text = %q, want the first 256 bytes of the key", got)
		}
	}
}

// TestEndedRestoreText proves the text of a restore that ended with no end
// write, for each state of its operation and each record of the swap.
//
// Removal test: remove the check of the swap record, or the check of CheckOnly.
func TestEndedRestoreText(t *testing.T) {
	t.Parallel()

	id := MintRestoreID()

	var in restoreInput

	in.ID, in.BackupID, in.PreBackupID = id, "bkp-aaa", "bkp-before"

	input, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("encode the input: %v", err)
	}

	in.CheckOnly = true

	check, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("encode the input of a check: %v", err)
	}

	steps := func(names ...string) []durable.StepRecord {
		out := make([]durable.StepRecord, 0, len(names))
		for _, name := range names {
			out = append(out, durable.StepRecord{Name: name, Result: nil, DoneAt: time.Time{}})
		}

		return out
	}

	const next = ": " + AfterSwapText + ": find the cause in the server log"

	command := ", then " + AfterSwapCommand + "bkp-before to restore the data from before this restore"

	for name, tc := range map[string]struct {
		state durable.State
		steps []durable.StepRecord
		input []byte
		text  string
	}{
		"canceled before": {durable.StateCanceled, steps(RestoreStepCopyBlobs), input, RestoreCanceledText},
		"stopped before":  {durable.StateFailed, steps(RestoreStepCopyBlobs), input, RestoreStoppedText},
		"canceled after":  {durable.StateCanceled, steps(RestoreStepSwap), input, "restore canceled" + next + command},
		"stopped after":   {durable.StateFailed, steps(RestoreStepSwap), input, "restore stopped with no end" + next + command},
		"finish not saved": {
			durable.StateFailed, steps(RestoreStepSwap, RestoreStepAfterApply), input,
			"restore stopped with no end" + next + command,
		},
		"no input": {durable.StateFailed, steps(RestoreStepSwap), []byte("{"), "restore stopped with no end" + next},
		"a check":  {durable.StateFailed, steps(RestoreStepSwap), check, RestoreStoppedText},
		"runs":     {durable.StateRunning, steps(RestoreStepSwap), input, ""},
	} {
		var op durable.Operation

		op.Key, op.State, op.Steps, op.Input = RestoreOperationKey(id), tc.state, tc.steps, tc.input

		got, ended, err := EndedRestoreText(op)
		if err != nil || got != tc.text || ended != (tc.text != "") {
			t.Errorf("%s: EndedRestoreText = %q, %v, %v, want %q", name, got, ended, err, tc.text)
		}
	}

	var unknown durable.Operation

	unknown.State = "x"

	if _, ended, err := EndedRestoreText(unknown); ended || !errors.Is(err, ErrCorrupt) {
		t.Errorf("EndedRestoreText of an unknown state = %v, %v, want ErrCorrupt", ended, err)
	}
}
