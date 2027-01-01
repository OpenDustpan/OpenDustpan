package run

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
			AllowFailure: false, ChangesResources: false, CountResources: false, Outputs: nil, TakesValues: false,
		})
	}

	tr := newGuardTransport()
	r := guardRun(t, tr, a)

	audit := new(sweepAudit)
	r.audit = audit

	sw, err := selectSweeper(w, newClock(stallTime/10).now)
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
// a step before it reaps the step process, at each kill site. At each group
// kill, the process of the step still has its entry in /proc: it runs, or it
// is a zombie that nobody reaped.
//
// Removal test: reap with cmd.Wait before the group kill of the end of the
// step, and /proc has no entry for the process at that kill.
func TestGroupKillRunsBeforeTheReap(t *testing.T) {
	t.Parallel()

	for _, site := range killSites() {
		t.Run(site.name, func(t *testing.T) {
			t.Parallel()

			var seen groupKillStates

			// The signal that fails is one that no site sends, so no kill fails.
			noFailure := site
			noFailure.failOn = syscall.SIGUSR2

			if res := runKillSite(t, noFailure, nil, seen.observe); res.reason == signalFailedReason {
				t.Fatalf("result = %+v, want no signal failure", res)
			}

			if got := seen.states(); len(got) == 0 || slices.Contains(got, "gone") {
				t.Fatalf("process entries at the group kills = %v, want the step process unreaped at each", got)
			}
		})
	}
}

// groupKillStates records, at each group kill, whether the process of the
// step still has its entry in /proc.
type groupKillStates struct {
	mu   sync.Mutex
	list []string
}

// observe records the state at a kill of the group with the number -target.
func (g *groupKillStates) observe(target int) {
	if target >= 0 {
		return
	}

	state := "present"
	if _, err := os.Stat("/proc/" + strconv.Itoa(-target) + "/stat"); err != nil {
		state = "gone"
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	g.list = append(g.list, state)
}

// states returns a copy of the recorded states.
func (g *groupKillStates) states() []string {
	g.mu.Lock()
	defer g.mu.Unlock()

	return slices.Clone(g.list)
}

// killSite is one place where the launcher kills the group of a step.
type killSite struct {
	name string
	// args and timeout are the program and the timeout of the step.
	args    []string
	timeout protocol.Duration
	// failOn is the signal whose kill returns the error.
	failOn syscall.Signal
	// trigger makes the site happen while the step runs. It may be nil. It calls
	// afterStart to run a change once the process of the step started: a change
	// before the start would refuse the step and never reach the kill site.
	trigger func(r *phaseRun, cancel context.CancelFunc, afterStart func(f func()))
}

// killSites lists the kill sites that a unit test can reach with no step user.
func killSites() []killSite {
	idle := []string{"sleep", "30"}
	ignoresInt := []string{"sh", "-c", `trap "" INT; sleep 30`}
	const timeoutMs = 200

	return []killSite{
		{"end of step", []string{"true"}, 0, syscall.SIGKILL, nil},
		{"timeout", idle, timeoutMs, syscall.SIGINT, nil},
		{"cancel", idle, 0, syscall.SIGINT, func(r *phaseRun, _ context.CancelFunc, after func(func())) {
			after(func() { r.set(func() { r.canceled = true }) })
		}},
		{"stop signal", idle, 0, syscall.SIGINT, func(r *phaseRun, _ context.CancelFunc, after func(func())) {
			stop := make(chan struct{})
			r.cfg.Stop = stop

			after(func() { close(stop) })
		}},
		{"grace", ignoresInt, timeoutMs, syscall.SIGKILL, nil},
		{"end of context", idle, 0, syscall.SIGKILL, func(_ *phaseRun, cancel context.CancelFunc, after func(func())) {
			after(cancel)
		}},
		{"lost claim", idle, 0, syscall.SIGKILL, func(r *phaseRun, _ context.CancelFunc, after func(func())) {
			after(r.markLost)
		}},
	}
}

// TestGroupKillFailureFailsTheStep gives each kill site a group kill that
// fails with EPERM, and a step with no step user. The kill itself reaches the
// process, so the step ends. The step fails closed with the reason of main, and
// a kill that fails with ESRCH (an empty group) does not fail the step.
//
// Removal test: let the failure of a signal only go to the log, and each EPERM
// row passes the step.
func TestGroupKillFailureFailsTheStep(t *testing.T) {
	t.Parallel()

	for _, site := range killSites() {
		t.Run(site.name+"/EPERM", func(t *testing.T) {
			t.Parallel()

			if res := runKillSite(t, site, syscall.EPERM, nil); res.reason != signalFailedReason {
				t.Fatalf("result = %+v, want the reason %q", res, signalFailedReason)
			}
		})

		t.Run(site.name+"/ESRCH", func(t *testing.T) {
			t.Parallel()

			if res := runKillSite(t, site, syscall.ESRCH, nil); res.reason == signalFailedReason {
				t.Fatalf("result = %+v, want no signal failure for an empty group", res)
			}
		})
	}
}

// runKillSite runs one step at the kill site. The kill of the signal failOn
// returns killErr, after it reached the process. The function observe, if it
// is not nil, runs before each kill.
func runKillSite(t *testing.T, site killSite, killErr error, observe func(target int)) stepResult {
	t.Helper()

	a := assignmentOf("", "")
	a.Steps = []protocol.Step{{
		Name: "only", Role: "hook", Args: site.args, Env: nil, Dir: "", Timeout: site.timeout,
		AllowFailure: false, ChangesResources: false, CountResources: false, Outputs: nil, TakesValues: false,
	}}

	r := guardRun(t, newGuardTransport(), a)
	r.cfg.Grace = func(bool) time.Duration { return 100 * time.Millisecond }

	r.kill = func(target int, sig syscall.Signal) error {
		if observe != nil {
			observe(target)
		}

		err := syscall.Kill(target, sig)
		if sig == site.failOn {
			return killErr
		}

		if err != nil {
			return fmt.Errorf("kill %d: %w", target, err)
		}

		return nil
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	if site.trigger != nil {
		site.trigger(r, cancel, afterStart(t, r))
	}

	return r.runStep(ctx, &r.sess.Assignment.Steps[0])
}

// afterStart returns a function that runs f once the process of the step has
// started, and never when the test ends first. The start is the moment when the
// launcher reads the identity of the process. A fixed wait from the beginning
// of the test is no start: under load the change came before the start, the
// step was refused, and no kill happened.
func afterStart(t *testing.T, r *phaseRun) func(f func()) {
	t.Helper()

	started := make(chan struct{})

	var once sync.Once

	read := r.processIdent
	r.processIdent = func(pid int) (processIdentity, error) {
		once.Do(func() { close(started) })

		return read(pid)
	}

	return func(f func()) {
		go func() {
			select {
			case <-started:
				f()
			case <-t.Context().Done():
			}
		}()
	}
}

// TestSignalFailureStartsNoNextStep checks that a failed group kill ends the
// phase: the second step never begins.
func TestSignalFailureStartsNoNextStep(t *testing.T) {
	t.Parallel()

	a := assignmentOf("", "")
	for _, name := range []string{"first", "second"} {
		a.Steps = append(a.Steps, protocol.Step{
			Name: name, Role: "hook", Args: []string{"true"}, Env: nil, Dir: "", Timeout: 0,
			AllowFailure: false, ChangesResources: false, CountResources: false, Outputs: nil, TakesValues: false,
		})
	}

	tr := newGuardTransport()
	r := guardRun(t, tr, a)
	r.kill = func(target int, sig syscall.Signal) error {
		if err := syscall.Kill(target, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
			t.Errorf("kill(%d, %d) = %v", target, sig, err)
		}

		return syscall.EPERM
	}

	fin := r.runSteps(t.Context())
	if fin.Succeeded || !strings.Contains(fin.Message, signalFailedReason) {
		t.Fatalf("finish = %+v, want a failed phase with %q", fin, signalFailedReason)
	}

	tr.mu.Lock()
	begins := tr.begins
	tr.mu.Unlock()

	if begins != 1 {
		t.Fatalf("begins = %d, want 1: the second step must not begin", begins)
	}
}

// TestSweepDoesNotCountAReapedZombie gives a zombie child that the sweep
// reaps: the new scan lists nothing and the sweep succeeds with one record.
//
// Removal test: remove the reap, and the zombie stays in the scan, so the sweep
// fails with survivor.
func TestSweepDoesNotCountAReapedZombie(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	z := w.add(77, 1, "zombie")
	z.zombie = true

	res, err := w.pid1(t, newClock(time.Millisecond)).sweep(t.Context())
	if err != nil || len(res.Kills) != 1 || res.Kills[0].PID != 77 {
		t.Fatalf("sweep = %+v, %v, want success with one record of process 77", res, err)
	}

	// Without the reap, the same zombie fails the sweep.
	w2 := newWorld(1)
	z2 := w2.add(77, 1, "zombie")
	z2.zombie = true
	z2.immune = true
	w2.reapDisabled = true

	res2, err2 := w2.pid1(t, newClock(time.Millisecond)).sweep(t.Context())
	if !errors.Is(err2, errSweepSurvivor) {
		t.Fatalf("sweep without the reap = %+v, %v, want a survivor failure", res2, err2)
	}
}

// TestSweepReapsNoRunningCommand proves that the sweep reaps only after the
// step command ended and was reaped: at each reap, no process of the step is
// left in /proc.
//
// Removal test: sweep before the reap of the step command, and the step
// process still has an entry at the first reap.
func TestSweepReapsNoRunningCommand(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	w.add(10, 1, "daemon")

	r, _, _ := sweepPhase(t, w, "only")

	var stepPID atomic.Int64

	r.kill = func(target int, sig syscall.Signal) error {
		stepPID.Store(int64(-target))

		return syscall.Kill(target, sig)
	}

	w.onReap = func() {
		pid := stepPID.Load()
		if pid == 0 {
			return
		}

		if _, err := os.Stat("/proc/" + strconv.FormatInt(pid, 10) + "/stat"); err == nil {
			t.Errorf("the step process %d still exists at a reap of the sweep", pid)
		}
	}

	if fin := r.runSteps(t.Context()); !fin.Succeeded {
		t.Fatalf("finish = %+v, want success", fin)
	}

	if stepPID.Load() == 0 {
		t.Fatal("the step process ID was not seen")
	}
}

// TestRefusedStartSweeps gives a start that the launcher refuses after the
// program ran: the store of the identity of the process fails. The launcher
// kills the group of the step and still sweeps, so a process that the step left
// in another session does not stay.
//
// Removal test: remove the sweep after the refused start, and the sweep makes
// no record.
func TestRefusedStartSweeps(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	w.add(10, 1, "escapee")

	r, tr, audit := sweepPhase(t, w, "only")

	// The first store is the starting state; the second is the identity of the
	// process, which onStart stores. It fails.
	stores := 0
	r.store.fault = func(op string) error {
		if op != opStore {
			return nil
		}

		stores++
		if stores == 2 {
			return io.ErrUnexpectedEOF
		}

		return nil
	}

	res := r.freshStep(t.Context(), &r.sess.Assignment.Steps[0])
	if !strings.Contains(res.reason, errStepState.Error()) {
		t.Fatalf("freshStep = %+v, want the local state error", res)
	}

	if len(audit.kills) != 1 || audit.kills[0].PID != 10 {
		t.Fatalf("kill records = %+v, want the sweep of process 10", audit.kills)
	}

	if end := endOf(t, tr, "only"); end.CleanupMode != protocol.CleanupPID1 {
		t.Fatalf("end = %+v, want the cleanup mode pid1", end)
	}
}

// TestSweepRunsAfterTheContextEnded gives a step whose context ends while the
// step runs. The group kill ends the step, and the sweep still runs and ends
// the escapee: the sweep does not take the canceled context.
//
// Removal test: pass the canceled context to the sweep, and it returns before
// any kill.
func TestSweepRunsAfterTheContextEnded(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	w.add(10, 1, "escapee")

	r, _, audit := sweepPhase(t, w, "only")
	r.sess.Assignment.Steps[0].Args = []string{"sleep", "30"}

	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(150*time.Millisecond, cancel)

	res := r.runStep(ctx, &r.sess.Assignment.Steps[0])
	if res.reason == "" && res.exitCode == 0 {
		t.Fatalf("result = %+v, want the step stopped by the end of the context", res)
	}

	if len(audit.kills) != 1 || audit.kills[0].PID != 10 {
		t.Fatalf("kill records = %+v, want the sweep of process 10 after the end of the context", audit.kills)
	}
}
