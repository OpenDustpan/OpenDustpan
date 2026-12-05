package run

import (
	"errors"
	"os"
	"os/exec"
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
		return processIdentity{bootID: "", start: ""}, nil
	}

	// The stored identity is empty: ":" is an empty boot ID and an empty
	// start time. Without the guard the two empty identities match and the
	// launcher kills the group.
	st := StepState{
		Name: "step", State: stepRunning, ExitCode: -1, Reason: "", StartedAt: "", FinishedAt: "",
		NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: 4242,
		PidStart: ":", BootID: "", Reported: false,
	}
	r.endOrphan(&st)

	if signals := rec.signals(); len(signals) != 0 {
		t.Fatalf("signals = %v, want no kill for an empty stored identity", signals)
	}
}

// TestProcessIDGuardsRefuseTheIDZero proves that the process ID guards
// refuse 0 and a negative ID before they read a stat file.
func TestProcessIDGuardsRefuseTheIDZero(t *testing.T) {
	t.Parallel()

	for _, pid := range []int{0, -1} {
		if _, err := readProcessIdentity(pid); !errors.Is(err, ErrStepState) {
			t.Fatalf("readProcessIdentity(%d) = %v, want ErrStepState", pid, err)
		}

		root, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatalf("open the root: %v", err)
		}

		t.Cleanup(func() {
			if closeErr := root.Close(); closeErr != nil {
				t.Errorf("close the root: %v", closeErr)
			}
		})

		if _, _, err = readGroupAndStart(root, pid); !errors.Is(err, ErrStepState) {
			t.Fatalf("readGroupAndStart(%d) = %v, want ErrStepState", pid, err)
		}
	}

	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("open the root: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the root: %v", closeErr)
		}
	})

	if members, err := scanGroupMembers(root, 0); err != nil || len(members) != 0 {
		t.Fatalf("scanGroupMembers(0) = %v, %v; want no member", members, err)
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
		return processIdentity{bootID: "0123abcd-0000", start: "42"}, nil
	}

	st := StepState{
		Name: "step", State: stepRunning, ExitCode: -1, Reason: "", StartedAt: "", FinishedAt: "",
		NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: 0,
		PidStart: "0123abcd-0000:42", BootID: "0123abcd-0000", Reported: false,
	}
	r.endOrphan(&st)

	if signals := rec.signals(); len(signals) != 0 {
		t.Fatalf("signals = %v, want no kill for pid 0", signals)
	}
}
