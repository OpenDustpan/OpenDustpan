//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package run

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestCloseOfAStoreWithNoDirectoryFails proves that a store that has no
// directory does not panic and returns an error.
func TestCloseOfAStoreWithNoDirectoryFails(t *testing.T) {
	t.Parallel()

	if err := NewStepState(nil).Close(); !errors.Is(err, ErrStepState) {
		t.Fatalf("Close = %v, want ErrStepState", err)
	}
}

// TestWaitRefusesAProcessThatDidNotStart proves that a process that cannot
// start is refused and that the launcher sends no signal to it.
func TestWaitRefusesAProcessThatDidNotStart(t *testing.T) {
	t.Parallel()

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	rec := &killRecorder{mu: sync.Mutex{}, calls: nil, pids: nil}
	r.kill = rec.kill

	cmd := exec.CommandContext(t.Context(), "/nonexistent/dustpan-launcher-program")

	if err := r.waitStarted("step", cmd); err == nil {
		t.Fatal("waitStarted = nil error, want a start failure")
	}

	if signals := rec.signals(); len(signals) != 0 {
		t.Fatalf("signals = %v, want no kill of a process that did not start", signals)
	}
}

// TestOwnsGroupRefusesAnEmptyStoredIdentity proves that an empty stored
// identity never matches a process, so the launcher kills no group.
func TestOwnsGroupRefusesAnEmptyStoredIdentity(t *testing.T) {
	t.Parallel()

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	rec := &killRecorder{mu: sync.Mutex{}, calls: nil, pids: nil}
	r.kill = rec.kill
	r.processIdent = func(int) (processIdentity, error) {
		return processIdentity{bootID: "", start: "", group: 0, session: 4242}, nil
	}

	// The stored identity is empty: ":" is an empty boot ID and an empty
	// start time. Without the guard the two empty identities match and the
	// launcher kills the group.
	st := StepState{
		Name: "step", State: stepRunning, ExitCode: -1, Reason: "", StartedAt: "", FinishedAt: "",
		NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: 4242,
		PidStart: ":", BootID: "", Sid: 0, Reported: false, CleanupMode: "", SweepFailure: "",
	}

	if err := r.endOrphan(t.Context(), &st); !errors.Is(err, ErrStepState) {
		t.Fatalf("endOrphan = %v, want ErrStepState", err)
	}

	if signals := rec.signals(); len(signals) != 0 {
		t.Fatalf("signals = %v, want no kill for an empty stored identity", signals)
	}
}

// TestProcessIDGuardsRefuseTheIDZero proves that the process ID guards
// refuse 0 and a negative ID before they read a stat file.
func TestProcessIDGuardsRefuseTheIDZero(t *testing.T) {
	t.Parallel()

	for _, pid := range []int{0, -1} {
		checkProcessIDGuard(t, pid)
	}

	if members, err := scanGroupMembers(guardRoot(t), 0); !errors.Is(err, ErrStepState) || members != nil {
		t.Fatalf("scanGroupMembers(0) = %v, %v; want ErrStepState and no member", members, err)
	}
}

// checkProcessIDGuard checks the two process ID guards for pid.
func checkProcessIDGuard(t *testing.T, pid int) {
	t.Helper()

	// The text names this guard: readStat refuses the same IDs
	// with another text, so the check fails when this guard is removed.
	_, err := readProcessIdentity(pid)
	if !errors.Is(err, ErrStepState) || !strings.Contains(err.Error(), "is not positive") {
		t.Fatalf("readProcessIdentity(%d) = %v, want the positive-ID guard", pid, err)
	}

	if _, err = readStat(guardRoot(t), pid); !errors.Is(err, ErrStepState) {
		t.Fatalf("readStat(%d) = %v, want ErrStepState", pid, err)
	}
}

// guardRoot returns an empty steps root that the test closes.
func guardRoot(t *testing.T) *os.Root {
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

	return root
}

// TestParseBootIDRefusesHostileContent proves that the boot ID of the kernel
// file is an allowlist: a longer value, a slash and an empty value are
// refused before the identity reaches the state file.
func TestParseBootIDRefusesHostileContent(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
		want bool
	}{
		{"a boot ID", "0123abcd-0000\n", true},
		{"65 characters", strings.Repeat("a", bootIDMaxLength+1) + "\n", false},
		{"a slash", "0123abcd/0000\n", false},
		{"a dot", "0123abcd.0000\n", false},
		{"an empty file", "\n", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := parseBootID([]byte(tt.raw))
			if (err == nil) != tt.want || (!tt.want && !errors.Is(err, ErrStepState)) {
				t.Fatalf("parseBootID(%q) = %v, want valid %t", tt.raw, err, tt.want)
			}
		})
	}
}

// TestReadGroupAndStartRefusesAHostileStat proves that a stat file that is
// not the kernel shape is refused: no closing parenthesis, 19 fields, and
// group 0.
func TestReadGroupAndStartRefusesAHostileStat(t *testing.T) {
	t.Parallel()

	stat := "S 1 42 42 0 -1 0 0 0 0 0 0 0 0 0 0 0 0 0 42"

	tests := []struct {
		name string
		raw  string
	}{
		{"no closing parenthesis", "42 (process " + stat},
		{"19 fields", "42 (process) S 1 42 42 0 -1 0 0 0 0 0 0 0 0 0 0 0 42"},
		// 20 fields, so the field count passes and the group check is the
		// one that refuses the stat file.
		{"negative group", "42 (process) S 1 -5 42 0 -1 0 0 0 0 0 0 0 0 0 0 0 0 42 0"},
		{"start with a letter", "42 (process) S 1 42 42 0 -1 0 0 0 0 0 0 0 0 0 0 0 0 0 4x"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			checkHostileStat(t, tt.raw)
		})
	}
}

// checkHostileStat checks that readStat refuses one stat file.
func checkHostileStat(t *testing.T, raw string) {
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

	if err = root.Mkdir("42", 0o700); err != nil {
		t.Fatalf("make the process directory: %v", err)
	}

	if err = root.WriteFile("42/stat", []byte(raw), 0o600); err != nil {
		t.Fatalf("write the stat file: %v", err)
	}

	if _, err = readStat(root, 42); !errors.Is(err, ErrStepState) {
		t.Fatalf("readStat = %v, want ErrStepState", err)
	}
}

// TestParseStatRefusesAMalformedFile proves the shape checks of the parser
// on their own: no closing parenthesis, 19 fields, and group 0.
func TestParseStatRefusesAMalformedFile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
	}{
		{"no closing parenthesis", "42 (process "},
		{"19 fields", "42 (process) S 1 42 42 0 -1 0 0 0 0 0 0 0 0 0 0 0 42"},
		// 20 fields, so the field count passes and the group check is the
		// one that refuses the stat file.
		{"negative group", "42 (process) S 1 -5 42 0 -1 0 0 0 0 0 0 0 0 0 0 0 0 42 0"},
		{"start with a letter", "42 (process) S 1 42 42 0 -1 0 0 0 0 0 0 0 0 0 0 0 0 0 4x"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if _, ok := parseStat([]byte(tt.raw)); ok {
				t.Fatalf("parseStat(%q) = ok, want a refusal", tt.raw)
			}
		})
	}
}

// TestReadGroupAndStartRefusesANonPositivePID proves that the stat reader
// refuses pid 0 and a negative pid before it reads a file.
func TestReadGroupAndStartRefusesANonPositivePID(t *testing.T) {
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

	// A valid stat file of pid 0 would satisfy a read that the guard must
	// refuse, so the test tells the guard from the read of the file system.
	if err = root.Mkdir("0", 0o700); err != nil {
		t.Fatalf("make the directory 0: %v", err)
	}

	valid := "0 (process) S 1 42 42 0 -1 0 0 0 0 0 0 0 0 0 0 0 0 0 42"
	if err = root.WriteFile(filepath.Join("0", "stat"), []byte(valid), 0o600); err != nil {
		t.Fatalf("write the stat file of pid 0: %v", err)
	}

	for _, pid := range []int{0, -1} {
		if _, err = readStat(root, pid); !errors.Is(err, ErrStepState) {
			t.Fatalf("readStat(%d) = %v, want ErrStepState", pid, err)
		}
	}
}

// TestEndOrphanRefusesAPidBelowOne proves that the orphan guard refuses a
// pid that is not positive.
func TestEndOrphanRefusesAPidBelowOne(t *testing.T) {
	t.Parallel()

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	rec := &killRecorder{mu: sync.Mutex{}, calls: nil, pids: nil}
	r.kill = rec.kill
	r.processIdent = func(int) (processIdentity, error) {
		return processIdentity{bootID: "0123abcd-0000", start: "42", group: 12345, session: 12345}, nil
	}

	st := StepState{
		Name:         "step",
		State:        stepRunning,
		ExitCode:     -1,
		Reason:       "",
		StartedAt:    "",
		FinishedAt:   "",
		NextLogSeq:   0,
		LogChunks:    0,
		LogSHA256:    "",
		LogNotStore:  false,
		Pid:          0,
		PidStart:     "0123abcd-0000:42",
		BootID:       "0123abcd-0000",
		Sid:          12345,
		Reported:     false,
		CleanupMode:  "",
		SweepFailure: "",
	}

	if err := r.endOrphan(t.Context(), &st); !errors.Is(err, ErrStepState) {
		t.Fatalf("endOrphan = %v, want ErrStepState", err)
	}

	if signals := rec.signals(); len(signals) != 0 {
		t.Fatalf("signals = %v, want no kill for pid 0", signals)
	}
}
