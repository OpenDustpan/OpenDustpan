//go:build linux

package run

import (
	"context"
	"errors"
	"os/exec"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// TestWaitEndReturnsAtTheEndAndDoesNotReap starts a real process, waits for
// its end through a pidfd and checks that the process stays a zombie until
// the caller reaps it.
func TestWaitEndReturnsAtTheEndAndDoesNotReap(t *testing.T) {
	t.Parallel()

	sys, err := newLinuxSys()
	if err != nil {
		t.Fatalf("newLinuxSys: %v", err)
	}

	cmd := exec.CommandContext(t.Context(), "true")
	if startErr := cmd.Start(); startErr != nil {
		t.Fatalf("start: %v", startErr)
	}

	done := make(chan error, 1)

	go func() { done <- sys.waitEnd(cmd.Process.Pid) }()

	// The wait ends with the deadline of a context, not with a read of the clock.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	select {
	case err = <-done:
		if err != nil {
			t.Fatalf("waitEnd: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("waitEnd did not return after the process ended")
	}

	// The process is a zombie: /proc still has it, and Wait reaps it.
	if _, statErr := sys.proc().ReadFile(strconv.Itoa(cmd.Process.Pid) + "/stat"); statErr != nil {
		t.Fatalf("the process is gone before the reap: %v", statErr)
	}

	if err := cmd.Wait(); err != nil {
		t.Fatalf("Wait: %v", err)
	}
}

// TestReapGivesErrNotReapedUntilTheChildEnds starts a child that does not
// end, calls the real reap on it and checks errNotReaped. The child then
// ends, and the next reap collects it.
func TestReapGivesErrNotReapedUntilTheChildEnds(t *testing.T) {
	t.Parallel()

	sys, err := newLinuxSys()
	if err != nil {
		t.Fatalf("newLinuxSys: %v", err)
	}

	// The child blocks on a read of its standard input until the test closes
	// the pipe.
	cmd := exec.CommandContext(t.Context(), "cat")

	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}

	if startErr := cmd.Start(); startErr != nil {
		t.Fatalf("start: %v", startErr)
	}

	pid := cmd.Process.Pid

	if reapErr := sys.reap(pid); !errors.Is(reapErr, errNotReaped) {
		t.Fatalf("reap of a running child = %v, want errNotReaped", reapErr)
	}

	if closeErr := stdin.Close(); closeErr != nil {
		t.Fatalf("close the pipe: %v", closeErr)
	}

	if waitErr := sys.waitEnd(pid); waitErr != nil {
		t.Fatalf("waitEnd: %v", waitErr)
	}

	if reapErr := sys.reap(pid); reapErr != nil {
		t.Fatalf("reap of an ended child = %v, want nil", reapErr)
	}

	// The reap above collected the child, so Wait finds no child. It still
	// ends the goroutines of the command.
	if waitErr := cmd.Wait(); !errors.Is(waitErr, syscall.ECHILD) {
		t.Fatalf("Wait after the reap = %v, want ECHILD", waitErr)
	}
}
