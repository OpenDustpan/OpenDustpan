package run

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// sweepAudit records the sweep records of a phase.
type sweepAudit struct {
	guardAudit

	smu      sync.Mutex
	kills    []SweepKill
	failures []string
}

func (a *sweepAudit) RecordSweepKill(_ context.Context, _, _ string, kill SweepKill) error {
	a.smu.Lock()
	defer a.smu.Unlock()

	a.kills = append(a.kills, kill)

	return nil
}

func (a *sweepAudit) RecordSweepFailure(_ context.Context, _, _, reason string) error {
	a.smu.Lock()
	defer a.smu.Unlock()

	a.failures = append(a.failures, reason)

	return nil
}

// sweepPhase returns a phase of the steps that runs real step processes and
// sweeps the fake world w.
func sweepPhase(t *testing.T, w *fakeWorld, steps ...string) (*phaseRun, *guardTransport, *sweepAudit) {
	t.Helper()

	a := assignmentOf("", "")
	for _, name := range steps {
		a.Steps = append(a.Steps, protocol.Step{
			Name: name, Role: "hook", Args: []string{"true"}, Env: nil, Dir: "", Timeout: 0,
			AllowFailure: false, ChangesResources: false, Outputs: nil,
		})
	}

	tr := newGuardTransport()
	r := guardRun(t, tr, a)

	audit := new(sweepAudit)
	r.audit = audit

	sw, err := selectSweeper(w, newClock(time.Millisecond).now)
	r.sweep, r.sweepInitErr = sw, err

	return r, tr, audit
}

// TestSweepFailureStartsNoNextStep gives a phase of two steps. The sweep of
// the first step leaves a process that the launcher cannot end. The second
// step never starts, the phase finishes failed, and the step end and the
// audit hold the reason.
//
// Removal test: let the phase go on after the failed sweep, and the second
// step begins.
func TestSweepFailureStartsNoNextStep(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	w.add(77, 1, "other-user").immune = true

	r, tr, audit := sweepPhase(t, w, "first", "second")

	fin := r.runSteps(t.Context())
	if fin.Succeeded || !strings.Contains(fin.Message, "the process sweep left 1 processes") {
		t.Fatalf("finish = %+v, want a failed phase with the sweep message", fin)
	}

	tr.mu.Lock()
	begins := tr.begins
	tr.mu.Unlock()

	if begins != 1 {
		t.Fatalf("begins = %d, want 1: the second step must not start", begins)
	}

	end := endOf(t, tr, "first")
	if end.SweepFailure != protocol.SweepFailureSurvivor || end.CleanupMode != protocol.CleanupPID1 {
		t.Fatalf("end = %+v, want the reason survivor and the mode pid1", end)
	}

	if len(audit.failures) != 1 || audit.failures[0] != "survivor" {
		t.Fatalf("failure records = %v, want one survivor", audit.failures)
	}
}

// TestSubreaperRefusalFailsTheFirstStep gives a failed subreaper call. The
// step begins, its command never starts, and the step end has exit code -1,
// the mode subreaper and the reason subreaper.
//
// Removal test: map the failed call to the mode process-group, and the
// command starts.
func TestSubreaperRefusalFailsTheFirstStep(t *testing.T) {
	t.Parallel()

	w := newWorld(4242)
	w.subreaper = syscall.EINVAL

	r, tr, audit := sweepPhase(t, w, "first", "second")
	r.start = func(*exec.Cmd) error {
		t.Error("the command of a refused step started")

		return nil
	}

	fin := r.runSteps(t.Context())
	if fin.Succeeded || !strings.Contains(fin.Message, "could not set the child subreaper flag") {
		t.Fatalf("finish = %+v, want a failed phase with the subreaper message", fin)
	}

	tr.mu.Lock()
	begins := tr.begins
	tr.mu.Unlock()

	if begins != 1 {
		t.Fatalf("begins = %d, want 1", begins)
	}

	end := endOf(t, tr, "first")
	if end.ExitCode != -1 || end.CleanupMode != protocol.CleanupSubreaper ||
		end.SweepFailure != protocol.SweepFailureSubreaper {
		t.Fatalf("end = %+v, want exit -1, mode subreaper and reason subreaper", end)
	}

	if len(audit.failures) != 1 || audit.failures[0] != "subreaper" {
		t.Fatalf("failure records = %v, want one subreaper", audit.failures)
	}
}

// TestSweepRecordsEachEndedProcess checks that the sweep writes a record of
// each ended process to the audit and a note to the log of the step.
func TestSweepRecordsEachEndedProcess(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	w.add(10, 1, "daemon")

	r, tr, audit := sweepPhase(t, w, "only")

	if fin := r.runSteps(t.Context()); !fin.Succeeded {
		t.Fatalf("finish = %+v, want success", fin)
	}

	if len(audit.kills) != 1 || audit.kills[0].PID != 10 || audit.kills[0].Comm != "daemon" {
		t.Fatalf("kill records = %+v, want process 10 (daemon)", audit.kills)
	}

	tr.mu.Lock()
	var log strings.Builder
	for seq := range len(tr.logs["only"]) {
		log.Write(tr.logs["only"][seq])
	}
	tr.mu.Unlock()

	if !strings.Contains(log.String(), "the process sweep ended process 10 (daemon).") {
		t.Fatalf("log = %q, want the note of the ended process", log.String())
	}

	if end := endOf(t, tr, "only"); end.CleanupMode != protocol.CleanupPID1 || end.SweepFailure != "" {
		t.Fatalf("end = %+v, want the mode pid1 and no failure", end)
	}
}

// TestGroupKillRunsBeforeTheReap proves that the launcher kills the group of
// a step before it reaps the step process. At the group kill, the process of
// the step is still a zombie in /proc.
//
// Removal test: reap with cmd.Wait before the group kill, and /proc has no
// entry for the process at the kill.
func TestGroupKillRunsBeforeTheReap(t *testing.T) {
	t.Parallel()

	w := newWorld(4242)
	r, _, _ := sweepPhase(t, w, "only")

	var (
		mu     sync.Mutex
		states []string
	)

	r.kill = func(target int, sig syscall.Signal) error {
		mu.Lock()
		defer mu.Unlock()

		pid := -target
		if target > 0 {
			pid = target
		}

		_, err := os.Stat("/proc/" + strconv.Itoa(pid) + "/stat")
		if err == nil {
			states = append(states, "present")
		} else {
			states = append(states, "gone")
		}

		return syscall.Kill(target, sig)
	}

	if fin := r.runSteps(t.Context()); !fin.Succeeded {
		t.Fatalf("finish = %+v, want success", fin)
	}

	mu.Lock()
	defer mu.Unlock()

	if len(states) == 0 {
		t.Fatal("no group kill at the end of the step")
	}

	for _, s := range states {
		if s != "present" {
			t.Fatalf("process entries at the group kills = %v, want the step process unreaped at each", states)
		}
	}
}
