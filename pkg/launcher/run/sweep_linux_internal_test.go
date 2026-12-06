//go:build linux

package run

import (
	"context"
	"os/exec"
	"strconv"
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
