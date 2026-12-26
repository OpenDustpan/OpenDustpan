package run

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// fakeHelper is a fake sweep helper for one fake world. Its effect runs in
// Start, like the work of a helper that ends the processes of the step user.
type fakeHelper struct {
	w        *fakeWorld
	startErr error
	exit     helperExit
	// effect runs at the start, under the lock of the world.
	effect func(w *fakeWorld)
	// block, when not nil, makes the wait of the helper block until it is
	// closed.
	block chan struct{}
	// hidden makes /proc not list the helper.
	hidden bool
	// replace, when not nil, changes the entry of the helper in /proc after
	// the start, so that the scan lists another process under its number.
	replace func(p *fakeProc)

	mu    sync.Mutex
	modes []string
	wg    sync.WaitGroup
}

func newFakeHelper(w *fakeWorld) *fakeHelper {
	return &fakeHelper{
		w: w, startErr: nil, exit: helperExit{Code: 0, Signal: 0}, effect: nil, block: nil, hidden: false,
		replace: nil, mu: sync.Mutex{}, modes: nil, wg: sync.WaitGroup{},
	}
}

// endStepUser is the effect of a helper that ends process pid of the step
// user: it becomes a zombie child of the launcher.
func endStepUser(pid int) func(*fakeWorld) {
	return func(w *fakeWorld) {
		if p, ok := w.procs[pid]; ok {
			p.zombie, p.ppid, p.immune = true, w.self, false
		}
	}
}

func (f *fakeHelper) starts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.modes...)
}

func (f *fakeHelper) runner() *helperRunner {
	return &helperRunner{Start: f.start}
}

func (f *fakeHelper) start(_ context.Context, mode string) (*helperProc, error) {
	f.mu.Lock()
	f.modes = append(f.modes, mode)
	pid := 900 + len(f.modes)
	f.mu.Unlock()

	if f.startErr != nil {
		return nil, f.startErr
	}

	f.w.mu.Lock()
	p := f.w.add(pid, f.w.self, "dustpan-sweep-hel")
	// A helper that ended is a zombie child until the launcher reaps it.
	p.zombie = f.block == nil

	start := p.start
	if f.effect != nil {
		f.effect(f.w)
	}

	if f.hidden {
		delete(f.w.procs, pid)
	}

	if f.replace != nil {
		f.replace(p)
	}
	f.w.mu.Unlock()

	f.wg.Add(1)

	return &helperProc{
		PID: pid, Start: start,
		Wait: func() (helperExit, error) {
			defer f.wg.Done()

			if f.block != nil {
				<-f.block
			}

			return f.exit, nil
		},
		Done: nil,
	}, nil
}

// pid1WithHelper returns a pid1 sweeper of w that runs fh.
func (w *fakeWorld) pid1WithHelper(t *testing.T, clock *fakeClock, fh *fakeHelper) *pid1Sweeper {
	t.Helper()

	p := w.pid1(t, clock)
	p.core.helper, p.core.helperMode = fh.runner(), "pid1"

	return p
}

// TestSweepHelperEndsAStepUserSurvivor gives a process of the step user that
// the kill of the launcher cannot end. The helper ends it, the new scan is
// empty, and the sweep succeeds with one record.
//
// Removal test: without the helper, the sweep fails with survivor.
func TestSweepHelperEndsAStepUserSurvivor(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	w.add(77, 1, "stepuser-daemon").immune = true

	fh := newFakeHelper(w)
	fh.effect = endStepUser(77)

	res, err := w.pid1WithHelper(t, newClock(time.Millisecond), fh).sweep(t.Context())
	if err != nil || res.Failure != protocol.SweepFailureNone {
		t.Fatalf("sweep = %+v, %v, want success", res, err)
	}

	if len(res.Kills) != 1 || res.Kills[0].PID != 77 {
		t.Fatalf("kills = %+v, want one record for process 77 and none for the helper", res.Kills)
	}

	if got := fh.starts(); len(got) != 1 || got[0] != "pid1" {
		t.Fatalf("helper starts = %v, want one start with pid1", got)
	}

	fh.wg.Wait()
}

// TestSweepHelperEndsAStepUserSurvivorInSubreaperMode is the same check for
// mode subreaper: the helper gets the argument list subreaper.
func TestSweepHelperEndsAStepUserSurvivorInSubreaperMode(t *testing.T) {
	t.Parallel()

	w := newWorld(4242)
	w.add(77, 4242, "stepuser-daemon").immune = true

	fh := newFakeHelper(w)
	fh.effect = endStepUser(77)

	s := w.subreaperSweeper(newClock(time.Millisecond))
	s.core.helper, s.core.helperMode = fh.runner(), "subreaper"

	res, err := s.sweep(t.Context())
	if err != nil || len(res.Kills) != 1 {
		t.Fatalf("sweep = %+v, %v, want success with one record", res, err)
	}

	if got := fh.starts(); len(got) != 1 || got[0] != "subreaper" {
		t.Fatalf("helper starts = %v, want one start with subreaper", got)
	}

	fh.wg.Wait()
}

// TestSweepHelperTimeoutFailsClosed gives a helper that never ends. The wait
// stops at the rest of the bound, the sweep fails with helper, and no next
// round runs. The test then ends the helper, so that its goroutine ends.
//
// Removal test: wait with no bound, and the sweep hangs.
func TestSweepHelperTimeoutFailsClosed(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	w.add(77, 1, "stepuser-daemon").immune = true

	fh := newFakeHelper(w)
	fh.block = make(chan struct{})

	// Each call of the clock moves 2.49 s, so that the rest of the bound is
	// a few milliseconds when the helper starts.
	res, err := w.pid1WithHelper(t, newClock(2490*time.Millisecond), fh).sweep(t.Context())

	close(fh.block)
	fh.wg.Wait()

	if !errors.Is(err, errSweepHelper) || res.Failure != protocol.SweepFailureHelper {
		t.Fatalf("sweep = %+v, %v, want the reason helper", res, err)
	}

	if got := fh.starts(); len(got) != 1 {
		t.Fatalf("helper starts = %v, want one: no next round after a failed helper", got)
	}
}

// TestSweepHelperStartFailureFailsClosed gives a start that fails with EACCES.
func TestSweepHelperStartFailureFailsClosed(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	fh := newFakeHelper(w)
	fh.startErr = syscall.EACCES

	res, err := w.pid1WithHelper(t, newClock(time.Millisecond), fh).sweep(t.Context())
	if !errors.Is(err, errSweepHelper) || !errors.Is(err, syscall.EACCES) ||
		res.Failure != protocol.SweepFailureHelper {
		t.Fatalf("sweep = %+v, %v, want the reason helper", res, err)
	}
}

// TestSweepHelperEndFailsClosed gives a helper that ends by SIGKILL, and one
// that ends with a nonzero exit code. Each fails the sweep with helper, also
// when the scan is empty.
func TestSweepHelperEndFailsClosed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		exit helperExit
	}{
		{"SIGKILL", helperExit{Code: 0, Signal: syscall.SIGKILL}},
		{"exit code 1", helperExit{Code: 1, Signal: 0}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(1)
			fh := newFakeHelper(w)
			fh.exit = tt.exit

			res, err := w.pid1WithHelper(t, newClock(time.Millisecond), fh).sweep(t.Context())
			if !errors.Is(err, errSweepHelper) || res.Failure != protocol.SweepFailureHelper {
				t.Fatalf("sweep = %+v, %v, want the reason helper", res, err)
			}

			fh.wg.Wait()
		})
	}
}

// TestSweepHelperSkipFailsClosed gives a helper that exits 0 and ends nothing.
// The new scan still lists the process, so the sweep fails and does not trust
// the exit code of the helper.
func TestSweepHelperSkipFailsClosed(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	w.add(77, 1, "stepuser-daemon").immune = true

	fh := newFakeHelper(w)

	res, err := w.pid1WithHelper(t, newClock(time.Millisecond), fh).sweep(t.Context())
	if err == nil || res.Failure != protocol.SweepFailureSurvivor {
		t.Fatalf("sweep = %+v, %v, want the reason survivor", res, err)
	}

	fh.wg.Wait()
}

// TestSweepHelperHiddenFailsWithProc gives a /proc that does not list the
// helper. The scan cannot see the step user, so the sweep fails with proc.
//
// Removal test: remove checkHelperVisible, and the sweep succeeds on a scan
// that hides the processes of the step user.
func TestSweepHelperHiddenFailsWithProc(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	fh := newFakeHelper(w)
	fh.hidden = true

	res, err := w.pid1WithHelper(t, newClock(time.Millisecond), fh).sweep(t.Context())
	if err == nil || res.Failure != protocol.SweepFailureProc {
		t.Fatalf("sweep = %+v, %v, want the reason proc", res, err)
	}

	fh.wg.Wait()
}

// TestSweepHelperReplacedFailsWithProc gives a /proc that lists another
// process under the number of the helper: another start time, or another
// parent. The scan does not show the helper that the launcher started, so
// the sweep fails with proc.
//
// Removal test: remove the compare of the start time and the parent in
// checkHelperVisible, and both rows succeed.
func TestSweepHelperReplacedFailsWithProc(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		replace func(p *fakeProc)
	}{
		{"another start time", func(p *fakeProc) { p.start += 1000 }},
		{"another parent", func(p *fakeProc) { p.ppid = 999 }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(1)
			fh := newFakeHelper(w)
			fh.replace = tt.replace

			res, err := w.pid1WithHelper(t, newClock(time.Millisecond), fh).sweep(t.Context())
			if err == nil || res.Failure != protocol.SweepFailureProc {
				t.Fatalf("sweep = %+v, %v, want the reason proc", res, err)
			}

			fh.wg.Wait()
		})
	}
}

// TestSweepRunsNoHelperForTheLauncherUser checks that a step with no step
// user starts no helper: the runner is nil, and a sweep with no runner works.
func TestSweepRunsNoHelperForTheLauncherUser(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	if h := newHelperRunner(stepIdentity{user: nil, self: testOwner(t), exe: ""}, w); h != nil {
		t.Fatal("newHelperRunner made a runner for the launcher user")
	}

	w.add(10, 1, "daemon")

	res, err := w.pid1(t, newClock(time.Millisecond)).sweep(t.Context())
	if err != nil || len(res.Kills) != 1 {
		t.Fatalf("sweep = %+v, %v, want success with one record", res, err)
	}
}

// TestPID1SweepExitsAfterAHelperFailure runs a phase in mode pid1 whose helper
// fails. The step end holds the reason helper, the audit has one record, the
// phase finishes failed, and no next step starts, so the launcher returns and
// exits.
func TestPID1SweepExitsAfterAHelperFailure(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	fh := newFakeHelper(w)
	fh.startErr = syscall.EACCES

	r, tr, audit := sweepPhase(t, w, "first", "second")
	r.sweep.setHelper(fh.runner())

	fin := r.runSteps(t.Context())
	if fin.Succeeded || !strings.Contains(fin.Message, "the sweep helper did not end the processes of the step user") {
		t.Fatalf("finish = %+v, want a failed phase with the helper message", fin)
	}

	tr.mu.Lock()
	begins := tr.begins
	tr.mu.Unlock()

	if begins != 1 {
		t.Fatalf("begins = %d, want 1: the second step must not start", begins)
	}

	if end := endOf(t, tr, "first"); end.SweepFailure != protocol.SweepFailureHelper {
		t.Fatalf("end = %+v, want the reason helper", end)
	}

	if len(audit.failures) != 1 || audit.failures[0] != "helper" {
		t.Fatalf("failure records = %v, want one helper", audit.failures)
	}
}

// TestHelperCmdGuards checks each guard of the start of the helper.
//
// Removal test for each row: change the field, and its row fails.
func TestHelperCmdGuards(t *testing.T) {
	t.Parallel()

	cred := &syscall.Credential{Uid: 20000, Gid: 20000, Groups: []uint32{}, NoSetGroups: false}
	cmd := helperCmd(t.Context(), cred, "subreaper")

	if cmd.Path != "/proc/self/exe" {
		t.Errorf("Path = %q, want /proc/self/exe", cmd.Path)
	}

	if len(cmd.Args) != 2 || cmd.Args[0] != "dustpan-sweep-helper" || cmd.Args[1] != "subreaper" {
		t.Errorf("Args = %q, want the helper name and subreaper", cmd.Args)
	}

	if cmd.Env == nil || len(cmd.Env) != 0 {
		t.Errorf("Env = %#v, want an empty list that is not nil", cmd.Env)
	}

	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setsid {
		t.Error("the helper does not start in a new session")
	}

	if cmd.SysProcAttr.Credential != cred {
		t.Error("the helper does not start with the credential of the step user")
	}

	if len(cmd.ExtraFiles) != 0 {
		t.Errorf("ExtraFiles = %v, want none", cmd.ExtraFiles)
	}
}

// TestCheckHelperExit checks that only exit code 0 is a success.
func TestCheckHelperExit(t *testing.T) {
	t.Parallel()

	if err := checkHelperExit(helperExit{Code: 0, Signal: 0}); err != nil {
		t.Fatalf("exit 0: %v", err)
	}

	for _, e := range []helperExit{{Code: 1, Signal: 0}, {Code: 0, Signal: syscall.SIGKILL}, {Code: 255, Signal: 0}} {
		if err := checkHelperExit(e); !errors.Is(err, errSweepHelper) {
			t.Errorf("exit %+v: %v, want errSweepHelper", e, err)
		}
	}
}

// TestGroupKillWaitForTheCommandIsBounded gives a step command whose wait does
// not end after the kill: a child that it left holds the pipe of its output.
// The wait stops at the bound and reports it, so the step can fail with the
// reason helper.
//
// Removal test: wait with cmd.Wait only, and the test waits for the child.
func TestGroupKillWaitForTheCommandIsBounded(t *testing.T) {
	t.Parallel()

	r := idcRun(nil, stepIdentity{user: nil, self: testOwner(t), exe: ""})
	r.helperBound = 50 * time.Millisecond

	var out strings.Builder

	cmd := exec.CommandContext(t.Context(), "sh", "-c", "sleep 1 & exit 0")
	cmd.Stdout = &out

	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}

	bounded, err := r.waitCommand(cmd)
	if err != nil || !bounded {
		t.Fatal("the wait for a command that holds its pipe was not bounded")
	}

	// The goroutine of the wait ends when the child ends: wait for it, so
	// that the goroutine check passes.
	timer := time.NewTimer(1500 * time.Millisecond)
	<-timer.C
}

// TestHelperBoundFailsTheStepWithTheReasonHelper checks that a step child that
// does not end in its bound gives the reason helper in the step end record.
func TestHelperBoundFailsTheStepWithTheReasonHelper(t *testing.T) {
	t.Parallel()

	audit := new(sweepAudit)
	r := idcRun(audit, stepIdentity{user: nil, self: testOwner(t), exe: ""})

	err := fmt.Errorf("%w: %w: it did not end", ErrStepSignal, errHelperBound)
	if res := r.signalFailed(t.Context(), "first", err); res.exitCode != -1 {
		t.Fatalf("result = %+v, want exit code -1", res)
	}

	if r.sweepFailure != protocol.SweepFailureHelper {
		t.Fatalf("sweepFailure = %q, want helper", r.sweepFailure)
	}

	if len(audit.failures) != 1 || audit.failures[0] != "helper" {
		t.Fatalf("failure records = %v, want one helper", audit.failures)
	}
}

// TestEndStepFailsClosedAtTheHelperBound runs endStep on a step command whose
// wait does not end after the group kill: a child that it left holds the pipe
// of its output, and the fake kill reaches nobody. The step fails with exit
// code -1 and the reason helper, and the audit has one helper record.
//
// Removal test: remove the case of the bound in endStep, and the step ends
// with exit code 0.
func TestEndStepFailsClosedAtTheHelperBound(t *testing.T) {
	t.Parallel()

	audit := new(sweepAudit)
	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	r.audit = audit
	r.kill = func(int, syscall.Signal) error { return nil }
	r.helperBound = 50 * time.Millisecond

	var out strings.Builder

	cmd := exec.CommandContext(t.Context(), "sh", "-c", "sleep 1 & exit 0")
	cmd.Stdout = &out

	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}

	r.closeFile(pw)

	step := stepOf()
	log := launcher.NewMasker(func([]byte) error { return nil })

	res := r.endStep(t.Context(), &startedStep{step: &step, cmd: cmd, log: log, pr: pr, pw: pw}, func() error {
		return pump(pr, log)
	})
	if res.exitCode != -1 || res.reason == "" {
		t.Errorf("result = %+v, want exit code -1 and a reason", res)
	}

	if r.sweepFailure != protocol.SweepFailureHelper {
		t.Errorf("sweepFailure = %q, want helper", r.sweepFailure)
	}

	audit.smu.Lock()
	failures := slices.Clone(audit.failures)
	audit.smu.Unlock()

	if len(failures) != 1 || failures[0] != "helper" {
		t.Errorf("failure records = %v, want one helper", failures)
	}

	// The goroutine of the wait ends when the child ends: wait for it, so
	// that the goroutine check passes.
	timer := time.NewTimer(1500 * time.Millisecond)
	<-timer.C
}
