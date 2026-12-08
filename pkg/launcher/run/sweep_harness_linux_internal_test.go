//go:build linux

package run

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// SweepHarness runs the subreaper sweep against the real kernel, in a test
// binary that the test started again as the launcher. It sets the child
// subreaper flag, runs one step that leaves a process behind, sweeps, and
// prints the process ID of the escapee and the number of records.
func SweepHarness(mode string) int {
	sys, err := newLinuxSys()
	if err != nil {
		return 2
	}

	sw, err := selectSweeper(sys, time.Now)
	if err != nil || sw.mode != protocol.CleanupSubreaper {
		return 3
	}

	step := stepCommand(mode)
	step.Stderr = os.Stderr

	out, err := step.Output()
	if err != nil {
		return 4
	}

	res, err := sw.sweep(context.Background())
	if err != nil {
		return 5
	}

	// The step printed the process ID of the escapee on its first line.
	if _, err = fmt.Fprintf(os.Stdout, "%s records=%d\n", strings.TrimSpace(string(out)), len(res.Kills)); err != nil {
		return 6
	}

	return 0
}

// stepCommand returns the step of a harness mode: a program that leaves a
// process behind.
func stepCommand(mode string) *exec.Cmd {
	switch mode {
	case "sweep-setsid":
		// A background process in its own session, with no controlling
		// terminal: the group kill of a step cannot reach it.
		return exec.CommandContext(context.Background(), "sh", "-c", `setsid sleep 300 >/dev/null 2>&1 & echo "pid=$!"`)
	case "sweep-double-fork":
		// A daemon: the shell forks a subshell that forks sleep and exits.
		return exec.CommandContext(
			context.Background(),
			"sh",
			"-c",
			`(sleep 300 >/dev/null 2>&1 3>&- & echo "pid=$!" >&3) 3>&1 >/dev/null`,
		)
	default:
		// The step is a subreaper itself: its orphan goes to the launcher
		// when the step ends.
		cmd := exec.CommandContext(context.Background(), "/proc/self/exe")
		cmd.Env = []string{"LAUNCHER_TEST_HELPER=sweep-nested-step", "PATH=" + os.Getenv("PATH")}

		return cmd
	}
}
