package run

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

const guardBoot = "0123abcd-0000-0000-0000-000000000000"

// guardState returns the state of a running step with the first process pid.
func guardState(pid int, pidStart string) StepState {
	return StepState{
		Claim: guardClaim, Name: "build", State: StepRunning, ExitCode: -1, StartedAt: time.Time{},
		FinishedAt: time.Time{}, LogChunks: 0, LogSHA256: "", NextLogSeq: 0, Pid: pid,
		PidStart: pidStart, Reported: false,
	}
}

// TestCloseOfAStoreWithNoDirectoryFails sends a nil store and a store with no
// root straight to Close. Without the guard, Close panics.
func TestCloseOfAStoreWithNoDirectoryFails(t *testing.T) {
	t.Parallel()

	var nilStore *StepStore

	for name, s := range map[string]*StepStore{"nil store": nilStore, "no root": NewStepState(nil)} {
		if err := s.Close(); err == nil {
			t.Errorf("%s: Close = nil, want an error", name)
		}
	}
}

// TestWaitRefusesAProcessThatDidNotStart sends a process that has no process
// record straight to waitStarted and to wait. Without a guard, each call
// panics, and waitStarted calls onStart.
func TestWaitRefusesAProcessThatDidNotStart(t *testing.T) {
	t.Parallel()

	var step protocol.Step

	step.Name = "build"

	for name, cmd := range map[string]*exec.Cmd{"nil process": new(exec.Cmd), "nil command": nil} {
		r, _ := guardRun("token")
		r.kill = func(int, syscall.Signal) error {
			t.Errorf("%s: a signal was sent", name)

			return nil
		}

		onStart := func(int) error {
			t.Errorf("%s: onStart was called", name)

			return nil
		}

		if res := r.waitStarted(t.Context(), cmd, &step, onStart); res.exitCode != -1 {
			t.Errorf("%s: waitStarted exit code = %d, want -1", name, res.exitCode)
		}

		if res := r.wait(t.Context(), cmd, &step); res.exitCode != -1 {
			t.Errorf("%s: wait exit code = %d, want -1", name, res.exitCode)
		}
	}
}

// TestOwnsGroupRefusesAnEmptyStoredIdentity gives ownsGroup a live first
// process and a fake host whose boot ID and start time are both empty, so
// that the empty stored identity matches them. Only the guard of the stored
// identity refuses. The signal function records a kill.
func TestOwnsGroupRefusesAnEmptyStoredIdentity(t *testing.T) {
	t.Parallel()

	procs := processIdent{
		boot:    func() (string, error) { return "", nil },
		start:   func(int) (string, error) { return "", nil },
		members: nil,
	}

	if owns, why := procs.ownsGroup(42, ""); owns || why == "" {
		t.Fatalf("ownsGroup = %t, %q; want false with a reason", owns, why)
	}

	r, _ := guardRun("token")

	var calls []int

	r.kill = func(pid int, _ syscall.Signal) error {
		calls = append(calls, pid)

		return nil
	}

	r.endOrphan(t.Context(), guardState(42, ""), procs)

	if len(calls) != 0 {
		t.Fatalf("endOrphan signaled %v, want no signal", calls)
	}
}

// TestProcessIDGuardsRefuseTheIDZero sends the ID 0 straight to each guard of
// a process ID, with a fake host that answers for the ID 0 with the stored
// identity. The ID 0 would signal the group of the caller. Each row removes
// the other layers: it fails when only its own guard is removed.
func TestProcessIDGuardsRefuseTheIDZero(t *testing.T) {
	t.Parallel()

	stored := guardBoot + "/100"
	member := groupMember{pid: 4243, ticks: "150"}

	// host answers for each ID, also 0, with the stored start time, unless
	// the first process has ended.
	host := func(firstEnded bool) processIdent {
		return processIdent{
			boot: func() (string, error) { return guardBoot, nil },
			start: func(pid int) (string, error) {
				if firstEnded && pid == 0 {
					return "", os.ErrNotExist
				}

				return "100", nil
			},
			members: func(int) ([]groupMember, error) { return []groupMember{member}, nil },
		}
	}

	tests := []struct {
		name string
		// run returns the signals and the audit entries of the call.
		run func(r *phaseRun, audit *recordingAudit) int
	}{
		{"endOrphan", func(r *phaseRun, audit *recordingAudit) int {
			r.endOrphan(t.Context(), guardState(0, stored), host(true))

			return len(audit.steps)
		}},
		{"ownsGroup", func(*phaseRun, *recordingAudit) int {
			if owns, _ := host(false).ownsGroup(0, stored); owns {
				return 1
			}

			return 0
		}},
		{"survivors", func(*phaseRun, *recordingAudit) int {
			found, _ := host(true).survivors(0, stored)

			return len(found)
		}},
		{"killProcess", func(r *phaseRun, _ *recordingAudit) int {
			r.killProcess(0)

			return 0
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r, audit := guardRun("token")

			var calls []int

			r.kill = func(pid int, _ syscall.Signal) error {
				calls = append(calls, pid)

				return nil
			}

			// A refusal by the guard of endOrphan writes no entry: the layers
			// below it would write one, so an entry shows a removed guard.
			if got := tt.run(r, audit); got != 0 {
				t.Errorf("the guard let the ID 0 pass: %d", got)
			}

			if len(calls) != 0 {
				t.Errorf("signals to %v, want no signal", calls)
			}
		})
	}
}

// TestEndOrphanWritesALogLineBeforeEachKill reads the log of endOrphan. The
// launcher has no audit sink, so the log line of the step, the process ID and
// the reason is the record of the kill.
func TestEndOrphanWritesALogLineBeforeEachKill(t *testing.T) {
	t.Parallel()

	stored := guardBoot + "/100"

	tests := []struct {
		name       string
		firstEnded bool
		wantPIDs   []string
	}{
		{"first process runs", false, []string{"pid=4242"}},
		{"survivors", true, []string{"pid=4243", "pid=4244"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			checkKillLog(t, stored, tt.firstEnded, tt.wantPIDs)
		})
	}
}

// checkKillLog runs endOrphan on a fake host and checks that the log holds
// one line for each wanted process, in order, and that each line is in the log
// before the signal to its process.
func checkKillLog(t *testing.T, stored string, firstEnded bool, wantPIDs []string) {
	t.Helper()

	procs := processIdent{
		boot: func() (string, error) { return guardBoot, nil },
		start: func(pid int) (string, error) {
			switch {
			case pid == 4242 && firstEnded:
				return "", os.ErrNotExist
			case pid == 4244:
				return "160", nil
			case pid == 4243:
				return "150", nil
			}

			return "100", nil
		},
		members: func(int) ([]groupMember, error) {
			return []groupMember{{pid: 4243, ticks: "150"}, {pid: 4244, ticks: "160"}}, nil
		},
	}

	var buf bytes.Buffer

	r, _ := guardRun("token")
	r.log = slog.New(slog.NewTextHandler(&buf, nil))

	signals := 0

	r.kill = func(pid int, _ syscall.Signal) error {
		signals++

		if strings.Count(buf.String(), "pid="+itoa(pid)) != 1 {
			t.Errorf("signal to %d without one log line before it", pid)
		}

		return nil
	}

	r.endOrphan(context.Background(), guardState(4242, stored), procs)

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != len(wantPIDs) || signals != len(wantPIDs) {
		t.Fatalf("log = %q and %d signals, want %d of each", buf.String(), signals, len(wantPIDs))
	}

	for i, line := range lines {
		for _, want := range []string{orphanKillMessage, "step=build", "reason=", wantPIDs[i]} {
			if !strings.Contains(line, want) {
				t.Errorf("line %d = %q, want %q in it", i, line, want)
			}
		}
	}
}

// itoa returns the process ID that a kill call with the ID pid signals: a
// negative ID is a group.
func itoa(pid int) string {
	return strconv.Itoa(max(pid, -pid))
}
