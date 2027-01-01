package run

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestBootIDInRefusesHostileContent checks that the boot ID of a stored
// process start is an allowlist of lower case hex digits and hyphens. A
// slash or a dot would change the path or the file name meaning.
func TestBootIDInRefusesHostileContent(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		pidStart string
		want     bool
	}{
		{"a boot ID", "0123abcd-0000:42", true},
		{"a slash", "0123abcd/0000:42", false},
		{"a dot", "0123abcd.0000:42", false},
		{"upper case", "0123ABCD:42", false},
		{"no start", "0123abcd", false},
		{"empty", "", false},
		{"empty boot ID", ":42", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, got := bootIDIn(tt.pidStart)
			if got != tt.want {
				t.Fatalf("bootIDIn(%q) = %t, want %t", tt.pidStart, got, tt.want)
			}
		})
	}
}

// TestStepStateRefusesHostileFile checks that a state file that the launcher
// did not write fails closed, also when its name leads outside the store.
func TestStepStateRefusesHostileFile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		file  string
		state string
		want  error
	}{
		{
			"a slash in the boot ID",
			"step", `{"name":"step","state":"running","exitCode":-1,"nextLogSeq":0,"logChunks":0,` +
				`"pidStart":"0123abcd/0000:42","bootID":"0123abcd/0000"}`,
			ErrStepState,
		},
		{
			"a dot in the boot ID",
			"step", `{"name":"step","state":"running","exitCode":-1,"nextLogSeq":0,"logChunks":0,` +
				`"pidStart":"0123abcd.0000:42","bootID":"0123abcd.0000"}`,
			ErrStepState,
		},
		{
			"an unknown state",
			"step", `{"name":"step","state":"gone","exitCode":0,"nextLogSeq":0,"logChunks":0}`, ErrStepState,
		},
		{
			"a negative sequence",
			"step", `{"name":"step","state":"done","exitCode":0,"nextLogSeq":-1,"logChunks":0}`, ErrStepState,
		},
		{
			"a bad name",
			"../escape", `{"name":"../escape","state":"done","exitCode":0,"nextLogSeq":0,"logChunks":0}`, ErrStepID,
		},
		{
			"a state that names another step",
			"step", `{"name":"other","state":"done","exitCode":0,"nextLogSeq":0,"logChunks":0}`, ErrStepState,
		},
		{
			"a hash of 63 hex digits",
			"step", `{"name":"step","state":"done","exitCode":0,"nextLogSeq":1,"logChunks":1,` +
				`"logSha256":"012345678901234567890123456789012345678901234567890123456789012"}`,
			ErrStepState,
		},
		{
			"a boot ID of 65 characters",
			"step", `{"name":"step","state":"running","exitCode":-1,"nextLogSeq":0,"logChunks":0,"pid":42,` +
				`"bootID":"01234567890123456789012345678901234567890123456789012345678901234"}`,
			ErrStepState,
		},
		{
			"an exit code above the bound",
			"step", `{"name":"step","state":"done","exitCode":256,"nextLogSeq":0,"logChunks":0}`, ErrStepState,
		},
		{
			"an exit code below the bound",
			"step", `{"name":"step","state":"done","exitCode":-2,"nextLogSeq":0,"logChunks":0}`, ErrStepState,
		},
		{
			"a hash that is not hex",
			"step", `{"name":"step","state":"done","exitCode":0,"nextLogSeq":1,"logChunks":1,` +
				`"logSha256":"zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz"}`,
			ErrStepState,
		},
		{
			"a next sequence below the chunk count",
			"step", `{"name":"step","state":"done","exitCode":0,"nextLogSeq":0,"logChunks":1}`, ErrStepState,
		},
		{
			"a negative pid",
			"step", `{"name":"step","state":"running","exitCode":-1,"nextLogSeq":0,"logChunks":0,"pid":-1}`,
			ErrStepState,
		},
		{
			"a running state with no pid",
			"step", `{"name":"step","state":"running","exitCode":-1,"nextLogSeq":0,"logChunks":0,"pid":0}`,
			ErrStepState,
		},
		{
			"a field that this release does not know",
			"step", `{"name":"step","state":"done","exitCode":0,"nextLogSeq":0,"logChunks":0,"surprise":true}`,
			ErrStepState,
		},
		{
			"a starting state with no pid",
			"step", `{"name":"step","state":"starting","exitCode":-1,"nextLogSeq":0,"logChunks":0,"pid":0}`,
			nil,
		},
		{
			"a start time that is not a number",
			"step", `{"name":"step","state":"running","exitCode":-1,"nextLogSeq":0,"logChunks":0,"pid":42,` +
				`"pidStart":"0123abcd-0000:12x","bootID":"0123abcd-0000"}`,
			ErrStepState,
		},
		{
			"a process start with another boot ID",
			"step", `{"name":"step","state":"running","exitCode":-1,"nextLogSeq":0,"logChunks":0,"pid":42,` +
				`"pidStart":"0123abcd-0000:42","bootID":"ffff0000-1111"}`,
			ErrStepState,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			checkHostileState(t, tt.file, tt.state, tt.want)
		})
	}
}

// checkHostileState loads one state file and checks the result. The file is
// always written inside the steps root, under the base name of the requested
// name: a hostile name that the store read anyway would hit that file and
// not answer with the refusal of the row, so the row proves the name check.
func checkHostileState(t *testing.T, file, state string, want error) {
	t.Helper()

	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("open the root: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the root: %v", closeErr)
		}
	})

	base := path.Base(file)
	if err = root.WriteFile(base, []byte(state), 0o600); err != nil {
		t.Fatalf("write the state file %q: %v", base, err)
	}

	store := NewStepState(root)

	_, err = store.Load(file)
	if want == nil {
		if err != nil {
			t.Fatalf("Load = %v, want the state", err)
		}

		return
	}

	if !errors.Is(err, want) {
		t.Fatalf("Load = %v, want %v", err, want)
	}
}

// TestStepStateRootRefusesEscape checks the os root layer on its own: it
// calls the file writer with the ID check bypassed, and the root refuses
// the escape.
func TestStepStateRootRefusesEscape(t *testing.T) {
	t.Parallel()

	parent := t.TempDir()
	steps := filepath.Join(parent, "steps")

	if err := os.Mkdir(steps, 0o700); err != nil {
		t.Fatalf("make the steps directory: %v", err)
	}

	root, err := os.OpenRoot(steps)
	if err != nil {
		t.Fatalf("open the steps root: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the steps root: %v", closeErr)
		}
	})

	store := NewStepState(root)

	err = store.writeFile("../escape", StepState{
		Name: "../escape", State: stepDone, ExitCode: 0, Reason: "", StartedAt: "", FinishedAt: "",
		NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: 0, PidStart: "", BootID: "", Sid: 0,
		Reported: false, CleanupMode: "", SweepFailure: "",
		UnstoredState: nil,
	})
	if err == nil {
		t.Fatal("writeFile = nil error, want the os root to refuse the escape")
	}

	if _, statErr := os.Stat(filepath.Join(parent, "escape")); statErr == nil {
		t.Fatal("the store made a file outside its directory")
	}
}

// TestStepStateValidateRefusesAHostileName checks that a state with a name
// that is not a step name fails closed in the validation itself, also when a
// caller skips the name check of the store.
func TestStepStateValidateRefusesAHostileName(t *testing.T) {
	t.Parallel()

	st := StepState{
		Name: "../x", State: stepDone, ExitCode: 0, Reason: "", StartedAt: "", FinishedAt: "",
		NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: 0, PidStart: "", BootID: "", Sid: 0,
		Reported: false, CleanupMode: "", SweepFailure: "",
		UnstoredState: nil,
	}

	if err := st.validate(); !errors.Is(err, ErrStepID) {
		t.Fatalf("validate = %v, want %v", err, ErrStepID)
	}
}

// TestStepStoreCloseRefusesAMissingRoot checks that a store with no root
// fails closed on close.
func TestStepStoreCloseRefusesAMissingRoot(t *testing.T) {
	t.Parallel()

	var store *StepStore

	if err := store.Close(); !errors.Is(err, ErrStepState) {
		t.Fatalf("Close = %v, want %v", err, ErrStepState)
	}

	if err := NewStepState(nil).Close(); !errors.Is(err, ErrStepState) {
		t.Fatalf("Close = %v, want %v", err, ErrStepState)
	}
}

// errCloseFault is the fault of the root close in a test.
var errCloseFault = errors.New("test fault: the root close fails")

// TestStepStoreCloseReportsTheCloseError checks that Close returns the error
// of the root and closes the root anyway. Removing the error branch makes
// the test fail: Close would return nil.
func TestStepStoreCloseReportsTheCloseError(t *testing.T) {
	t.Parallel()

	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("open the steps root: %v", err)
	}

	store := NewStepState(root)
	store.fault = func(op string) error {
		if op == opCloseRoot {
			return errCloseFault
		}

		return nil
	}

	if err := store.Close(); !errors.Is(err, errCloseFault) {
		t.Fatalf("Close = %v, want the fault", err)
	}

	// The root is closed: a file call on it fails.
	if _, err := root.Stat("."); err == nil {
		t.Fatal("Stat on the root = nil error, want an error: the root must be closed")
	}
}

// TestStepStoreRemoveRefusesAHostileName checks that Remove refuses a name
// that leads outside the store before it touches the file system.
func TestStepStoreRemoveRefusesAHostileName(t *testing.T) {
	t.Parallel()

	parent := t.TempDir()
	steps := filepath.Join(parent, "steps")

	if err := os.Mkdir(steps, 0o700); err != nil {
		t.Fatalf("make the steps directory: %v", err)
	}

	escape := filepath.Join(parent, "x")
	if err := os.WriteFile(escape, []byte("keep"), 0o600); err != nil {
		t.Fatalf("write the file outside the store: %v", err)
	}

	root, err := os.OpenRoot(steps)
	if err != nil {
		t.Fatalf("open the steps root: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the steps root: %v", closeErr)
		}
	})

	if err = NewStepState(root).Remove("../x"); !errors.Is(err, ErrStepID) {
		t.Fatalf("Remove = %v, want %v", err, ErrStepID)
	}

	if _, statErr := os.Stat(escape); statErr != nil {
		t.Fatalf("Remove touched the file outside the store: %v", statErr)
	}
}

// TestStepStoreWriteFileFailsClosed checks each failed step of the state
// write: the store returns the error, removes the temporary file, and keeps
// the previous state file.
func TestStepStoreWriteFileFailsClosed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		op   string
	}{
		{"a write failure", opWrite},
		{"a sync failure", opSync},
		{"a close failure", opClose},
		{"a rename failure", opRename},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			checkWriteFileFails(t, tt.op)
		})
	}
}

// checkWriteFileFails stores one state, fails one operation of the next
// store, and checks the error, the missing temporary file and the previous
// state.
func checkWriteFileFails(t *testing.T, op string) {
	t.Helper()

	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("open the steps root: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the steps root: %v", closeErr)
		}
	})

	store := NewStepState(root)

	previous := StepState{
		Name: "step", State: stepDone, ExitCode: 1, Reason: "", StartedAt: "", FinishedAt: "",
		NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: 0, PidStart: "", BootID: "", Sid: 0,
		Reported: false, CleanupMode: "", SweepFailure: "",
		UnstoredState: nil,
	}
	if err = store.Store("step", previous); err != nil {
		t.Fatalf("store the previous state: %v", err)
	}

	store.fault = func(got string) error {
		if got == op {
			return io.ErrUnexpectedEOF
		}

		return nil
	}

	next := previous
	next.ExitCode = 2

	if err = store.Store("step", next); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("Store with the %q fault = %v, want the fault", op, err)
	}

	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		t.Fatalf("read the steps root: %v", err)
	}

	if len(entries) != 1 || entries[0].Name() != "step" {
		t.Fatalf("entries = %v, want only the previous state file", entries)
	}

	store.fault = nil

	stored, err := store.Load("step")
	if err != nil {
		t.Fatalf("load the previous state: %v", err)
	}

	if stored.ExitCode != previous.ExitCode {
		t.Fatalf("stored exit code = %d, want the previous %d", stored.ExitCode, previous.ExitCode)
	}
}

// TestStepStoreFailTempReportsTheRemoveError checks that a temporary file
// that cannot be removed joins its error, and that the previous state stays.
func TestStepStoreFailTempReportsTheRemoveError(t *testing.T) {
	t.Parallel()

	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("open the steps root: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the steps root: %v", closeErr)
		}
	})

	store := NewStepState(root)

	previous := StepState{
		Name: "step", State: stepDone, ExitCode: 1, Reason: "", StartedAt: "", FinishedAt: "",
		NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: 0, PidStart: "", BootID: "", Sid: 0,
		Reported: false, CleanupMode: "", SweepFailure: "",
		UnstoredState: nil,
	}
	if err = store.Store("step", previous); err != nil {
		t.Fatalf("store the previous state: %v", err)
	}

	store.fault = func(op string) error {
		if op == opWrite || op == opRemoveTemp {
			return io.ErrUnexpectedEOF
		}

		return nil
	}

	next := previous
	next.ExitCode = 2

	if err = store.Store("step", next); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("Store = %v, want the fault", err)
	}

	// The write fault and the failed removal of the temporary file are both
	// in the error text.
	if count := countUnexpectedEOF(err); count != 2 {
		t.Fatalf("Store = %v, want the write error and the removal error", err)
	}

	store.fault = nil

	stored, err := store.Load("step")
	if err != nil {
		t.Fatalf("load the previous state: %v", err)
	}

	if stored.ExitCode != previous.ExitCode {
		t.Fatalf("stored exit code = %d, want the previous %d", stored.ExitCode, previous.ExitCode)
	}
}

// countUnexpectedEOF returns how often the text of err holds the test fault.
func countUnexpectedEOF(err error) int {
	if err == nil {
		return 0
	}

	return strings.Count(err.Error(), io.ErrUnexpectedEOF.Error())
}

// TestScanGroupMembersFailsClosed checks that a failed read of one stat file
// gives no group list at all: a partial list could leave an orphan running.
func TestScanGroupMembersFailsClosed(t *testing.T) {
	t.Parallel()

	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("open the root: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the root: %v", closeErr)
		}
	})

	if err = root.Mkdir("1234", 0o700); err != nil {
		t.Fatalf("make the process directory: %v", err)
	}

	if err = root.Mkdir("1234/stat", 0o700); err != nil {
		t.Fatalf("make the stat directory: %v", err)
	}

	members, err := scanGroupMembers(root, 1234)
	if err == nil {
		t.Fatal("scanGroupMembers = nil error, want a failure of the stat read")
	}

	if members != nil {
		t.Fatalf("scanGroupMembers = %v, want no partial list", members)
	}
}

// TestScanGroupMembersRefusesNonPositivePID checks that an entry that is not
// a process ID, such as 0 or -1, is never a member of a group.
func TestScanGroupMembersRefusesNonPositivePID(t *testing.T) {
	t.Parallel()

	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("open the root: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the root: %v", closeErr)
		}
	})

	stat := "S 1 42 42 0 -1 0 0 0 0 0 0 0 0 0 0 0 0 0 42"

	// The entry 42 is a live stat line in the group 42, so a scan of
	// another group reads it.
	for _, pid := range []string{"0", "-1", "42"} {
		if err = root.Mkdir(pid, 0o700); err != nil {
			t.Fatalf("make the process directory %q: %v", pid, err)
		}

		if err = root.WriteFile(pid+"/stat", []byte(pid+" (process) "+stat), 0o600); err != nil {
			t.Fatalf("write the stat file %q: %v", pid, err)
		}
	}

	members, err := scanGroupMembers(root, 42)
	if err != nil {
		t.Fatalf("scanGroupMembers = %v", err)
	}

	if len(members) != 1 || members[0] != 42 {
		t.Fatalf("scanGroupMembers = %v, want the one member 42 and not 0 or -1", members)
	}

	// A group id that is not positive is no group: the scan fails before it
	// reads any stat file, and it never answers with an empty list.
	for _, pgid := range []int{0, -1} {
		members, err = scanGroupMembers(root, pgid)
		if !errors.Is(err, ErrStepState) || members != nil {
			t.Fatalf("scanGroupMembers(%d) = %v, %v; want ErrStepState and no list", pgid, members, err)
		}
	}
}

// TestStepStoreRemoveReportsTheRemoveError proves that Remove reports an
// error of the root that is not a missing file instead of returning nil:
// the entry is a directory that holds a file, so its removal fails. The
// error branch of Remove wraps the error with the name of the step.
// Removing the branch makes the test fail: Remove would then return nil.
func TestStepStoreRemoveReportsTheRemoveError(t *testing.T) {
	t.Parallel()

	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("open the steps root: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the steps root: %v", closeErr)
		}
	})

	if err := root.Mkdir("step", 0o700); err != nil {
		t.Fatalf("make the step directory: %v", err)
	}

	if err := root.WriteFile("step/file", []byte("keep"), 0o600); err != nil {
		t.Fatalf("write the file in the step directory: %v", err)
	}

	if err := NewStepState(root).Remove("step"); err == nil {
		t.Fatal("Remove = nil error, want the error of removing the directory")
	}
}

// TestStepStateRefusesABadSweepValue gives a state file with a cleanup mode
// or a sweep failure that the launcher never stores. Each is on an allowlist.
//
// Removal test: remove validateSweep from validate, and each bad row passes.
func TestStepStateRefusesABadSweepValue(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		mode    protocol.CleanupMode
		failure protocol.SweepFailure
		want    bool
	}{
		{"no values", "", "", true},
		{"pid1", protocol.CleanupPID1, "", true},
		{"subreaper and its failure", protocol.CleanupSubreaper, protocol.SweepFailureSubreaper, true},
		{"every failure", protocol.CleanupPID1, protocol.SweepFailureCapTime, true},
		{"an upper case mode", "PID1", "", false},
		{"a mode with a space", "pid1 ", "", false},
		{"a cgroup mode", "cgroup", "", false},
		{"a long mode", protocol.CleanupMode(strings.Repeat("a", 4096)), "", false},
		{"an unknown failure", protocol.CleanupPID1, "ok", false},
		{"a failure with a space", protocol.CleanupPID1, "survivor ", false},
		{"a long failure", protocol.CleanupPID1, protocol.SweepFailure(strings.Repeat("a", 4096)), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			st := StepState{
				Name: "step", State: stepDone, ExitCode: 0, Reason: "", StartedAt: "", FinishedAt: "",
				NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: 0, PidStart: "", BootID: "",
				Sid: 0, Reported: false, CleanupMode: tt.mode, SweepFailure: tt.failure,
				UnstoredState: nil,
			}

			err := st.validate()
			if (err == nil) != tt.want || (err != nil && !errors.Is(err, ErrStepState)) {
				t.Fatalf("validate = %v, want ok %t and ErrStepState on a refusal", err, tt.want)
			}
		})
	}
}
