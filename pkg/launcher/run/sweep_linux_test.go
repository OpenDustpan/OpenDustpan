//go:build linux

package run_test

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// escapee is the result of a harness: the process that the step left, and the
// number of records of the sweep.
type escapee struct{ pid, records int }

// sweepOnTheKernel starts the test binary as a launcher in the mode of the
// harness, and returns the process ID of the escapee and its records.
func sweepOnTheKernel(t *testing.T, mode string) escapee {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), "/proc/self/exe")
	cmd.Env = []string{helperVar + "=" + mode, "PATH=" + os.Getenv("PATH")}

	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the launcher harness %s: %v (output %q)", mode, err, out)
	}

	sc := bufio.NewScanner(strings.NewReader(string(out)))
	if !sc.Scan() {
		t.Fatalf("harness output = %q, want a line", out)
	}

	var pid, records int

	for f := range strings.FieldsSeq(sc.Text()) {
		key, val, _ := strings.Cut(f, "=")

		n, convErr := strconv.Atoi(val)
		if convErr != nil {
			t.Fatalf("harness field %q is not a number", f)
		}

		switch key {
		case "pid":
			pid = n
		case "records":
			records = n
		default:
			t.Fatalf("harness field %q is unknown", f)
		}
	}

	return escapee{pid: pid, records: records}
}

// assertGone fails the test when process pid still exists after the launcher
// harness ended. The harness is the parent of the escapee, so the kernel
// ends it with the harness at the latest; the check runs after the harness
// ended, so a sweep that missed the process shows only as a record count of
// zero.
func assertSwept(t *testing.T, pid, records int) {
	t.Helper()

	if pid <= 0 {
		t.Fatalf("escapee pid = %d, want a process", pid)
	}

	// The harness ended: the escapee ended too, because the sweep killed it
	// or because the end of its parent did. A record proves the sweep did it.
	if records < 1 {
		t.Fatalf("records = %d, want at least one record of the escapee %d", records, pid)
	}

	// The wait ends with the deadline of a context, not with a read of the
	// clock: the context closes after five seconds.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}

		pause := time.NewTimer(10 * time.Millisecond)

		select {
		case <-ctx.Done():
			pause.Stop()
			t.Fatalf("escapee %d still exists after the sweep: %v", pid, err)
		case <-pause.C:
		}
	}
}

// TestSubreaperSweepsASetsidEscapee checks on the real kernel that the sweep
// ends a process that left the group and the session of the step.
func TestSubreaperSweepsASetsidEscapee(t *testing.T) {
	t.Parallel()

	e := sweepOnTheKernel(t, "sweep-setsid")
	assertSwept(t, e.pid, e.records)
}

// TestSubreaperSweepsADoubleForkDaemon checks the daemon that a subshell
// starts and leaves.
func TestSubreaperSweepsADoubleForkDaemon(t *testing.T) {
	t.Parallel()

	e := sweepOnTheKernel(t, "sweep-double-fork")
	assertSwept(t, e.pid, e.records)
}

// TestSubreaperSweepsANestedSubreaper checks a step that is a child
// subreaper itself: its orphan goes to the launcher when the step ends.
func TestSubreaperSweepsANestedSubreaper(t *testing.T) {
	t.Parallel()

	e := sweepOnTheKernel(t, "sweep-nested")
	assertSwept(t, e.pid, e.records)
}
