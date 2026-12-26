package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

var errClock = errors.New("no clock")

// renewTransport answers each renewal with the lease, after the hook ran.
type renewTransport struct {
	*guardTransport

	lease protocol.Duration
	hook  func(ctx context.Context)
}

// Do implements session.Transport.
func (t *renewTransport) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	if req.Path != protocol.PathSessionRenew {
		return t.guardTransport.Do(ctx, req)
	}

	if t.hook != nil {
		t.hook(ctx)
	}

	body, err := json.Marshal(protocol.RenewResponse{
		ExpiresAt: guardClock(), Lease: t.lease, Canceled: false, SessionOpen: false,
	})
	if err != nil {
		return nil, fmt.Errorf("encode the renewal answer: %w", err)
	}

	return &session.Response{Status: 200, Body: body, RetryAfter: 0}, nil
}

// leaseRun returns a run whose renewals go to tr.
func leaseRun(t *testing.T, tr *renewTransport) *phaseRun {
	t.Helper()

	r := guardRun(t, tr.guardTransport, assignmentOf("", ""))
	r.cfg.Client.Transport = tr

	return r
}

// TestRenewClaimSetsTheEndOfTheLease checks the lease that a renewal starts. The
// session of the test has a lease of one minute.
func TestRenewClaimSetsTheEndOfTheLease(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		lease time.Duration
		want  time.Duration
	}{
		{"the lease of the answer", 30 * time.Second, 30 * time.Second},
		{"a lease over the limit", 24 * time.Hour, runner.MaxLease},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			now := 100 * time.Second
			tr := &renewTransport{guardTransport: newGuardTransport(), lease: protocol.FromStd(tc.lease), hook: nil}
			r := leaseRun(t, tr)
			r.clock = func() (time.Duration, error) { return now, nil }

			// The answer takes 7 seconds: the lease counts from the request.
			tr.hook = func(context.Context) { now += 7 * time.Second }

			if err := r.renewClaim(t.Context()); err != nil {
				t.Fatalf("renewClaim: %v", err)
			}

			if want := 100*time.Second + tc.want - leaseMargin; r.leaseEnds != want {
				t.Fatalf("the lease ends at %v, want %v", r.leaseEnds, want)
			}

			if want := max(tc.want/renewParts, minRenewEvery); r.renewEvery() != want {
				t.Fatalf("renewEvery = %v, want %v", r.renewEvery(), want)
			}
		})
	}
}

// TestARenewalHasALimit checks that one renewal never waits for longer than a
// third of the shortest lease.
func TestARenewalHasALimit(t *testing.T) {
	t.Parallel()

	tr := &renewTransport{
		guardTransport: newGuardTransport(),
		lease:          protocol.FromStd(time.Minute),
		hook: func(ctx context.Context) {
			end, ok := ctx.Deadline()
			if left := time.Until(end); !ok || left > runner.MinLease/3 {
				t.Errorf("the renewal has %v left, want at most %v", left, runner.MinLease/3)
			}
		},
	}

	if err := leaseRun(t, tr).renewClaim(t.Context()); err != nil {
		t.Fatalf("renewClaim: %v", err)
	}
}

// TestLeaseEnded checks the end of the lease at its edge, and that a clock that
// fails ends it.
func TestLeaseEnded(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		now  time.Duration
		err  error
		want bool
	}{
		{"before the end", time.Minute - 1, nil, false},
		{"at the end", time.Minute, nil, true},
		{"after the end", math.MaxInt64, nil, true},
		{"no clock", 0, errClock, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
			r.leaseEnds = time.Minute
			r.clock = func() (time.Duration, error) { return tc.now, tc.err }

			if got := r.leaseEnded(); got != tc.want {
				t.Fatalf("leaseEnded = %t, want %t", got, tc.want)
			}

			reason := ""
			if tc.want {
				reason = claimLostReason
			}

			// No loop watches the lease here: the check before a start works
			// alone.
			if got := r.endReason(); got != reason || r.isLost() != tc.want {
				t.Fatalf("endReason = %q, lost = %t; want %q, %t", got, r.isLost(), reason, tc.want)
			}
		})
	}
}

// TestBootClockMoves checks that the clock of the machine moves forward.
func TestBootClockMoves(t *testing.T) {
	t.Parallel()

	first, err := bootClock()
	if err != nil {
		t.Fatalf("bootClock: %v", err)
	}

	timer := time.NewTimer(20 * time.Millisecond)
	defer timer.Stop()

	<-timer.C

	second, err := bootClock()
	if err != nil {
		t.Fatalf("bootClock: %v", err)
	}

	if d := second - first; d < 20*time.Millisecond || d > time.Minute {
		t.Fatalf("the clock moved by %v in 20 ms", d)
	}
}

// TestRenewClaimRefusesAnAnswerWithNoLease checks that such an answer, and a
// clock that fails, do not move the end of the lease.
func TestRenewClaimRefusesAnAnswerWithNoLease(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		lease time.Duration
		clock error
		want  error
	}{
		{"no lease", 0, nil, errNoLease},
		{"a negative lease", -time.Second, nil, errNoLease},
		{"no clock", time.Minute, errClock, errClock},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tr := &renewTransport{guardTransport: newGuardTransport(), lease: protocol.FromStd(tc.lease), hook: nil}
			r := leaseRun(t, tr)
			r.leaseEnds = time.Second
			r.clock = func() (time.Duration, error) { return time.Hour, tc.clock }

			if err := r.renewClaim(t.Context()); !errors.Is(err, tc.want) || r.leaseEnds != time.Second {
				t.Fatalf("renewClaim = %v, the lease ends at %v; want %v and 1s", err, r.leaseEnds, tc.want)
			}
		})
	}
}

// TestRenewalsKeepAShortLease runs the renewals and the watch of the lease on a
// fake clock for ten minutes. One renewal with no answer, and slow answers, never
// lose the claim, also with the shortest lease.
func TestRenewalsKeepAShortLease(t *testing.T) {
	t.Parallel()

	slow := func(d time.Duration) func(context.Context, *renewTransport, int) {
		return func(context.Context, *renewTransport, int) {
			timer := time.NewTimer(d)
			defer timer.Stop()

			<-timer.C
		}
	}
	hung := func(ctx context.Context, _ *renewTransport, n int) {
		if n%5 == 0 {
			<-ctx.Done()
		}
	}
	// An answer with no lease is a renewal that fails at once.
	failsTwice := func(_ context.Context, tr *renewTransport, n int) {
		tr.lease = protocol.FromStd(runner.MinLease)
		if n%4 > 1 {
			tr.lease = 0
		}
	}

	for _, tc := range []struct {
		name  string
		lease time.Duration
		hook  func(ctx context.Context, tr *renewTransport, n int)
	}{
		{"each fifth renewal hangs", runner.MinLease, hung},
		{"two renewals of four fail", runner.MinLease, failsTwice},
		{"answers after 9 seconds", runner.MinLease, slow(9 * time.Second)},
		{"the default lease", runner.DefaultLease, hung},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { keepsTheLease(t, tc.lease, tc.hook) })
		})
	}
}

// keepsTheLease fails when the claim is lost in ten minutes.
func keepsTheLease(t *testing.T, lease time.Duration, hook func(ctx context.Context, tr *renewTransport, n int)) {
	t.Helper()

	n := 0
	tr := &renewTransport{guardTransport: newGuardTransport(), lease: protocol.FromStd(lease), hook: nil}
	tr.hook = func(ctx context.Context) {
		n++
		hook(ctx, tr, n)
	}

	const length = 10 * time.Minute

	ctx, cancel := context.WithTimeout(t.Context(), length)
	defer cancel()

	end, _ := ctx.Deadline()
	r := leaseRun(t, tr)
	r.clock = func() (time.Duration, error) { return length - time.Until(end), nil }

	if err := r.renewClaim(t.Context()); err != nil {
		t.Fatalf("renewClaim: %v", err)
	}

	var loops sync.WaitGroup

	loops.Go(func() { r.renewLoop(ctx) })
	loops.Go(func() { r.watchLease(ctx) })
	loops.Wait()

	if r.isLost() {
		t.Fatalf("the claim is lost after %d renewals", n)
	}
}

// sleeper starts a process that runs for a minute in its own session.
func sleeper(t *testing.T) *exec.Cmd {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), "sleep", "60")
	cmd.SysProcAttr = sysProcAttr()

	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}

	return cmd
}

// wantKilled reaps cmd and checks that SIGKILL ended it.
func wantKilled(t *testing.T, cmd *exec.Cmd) {
	t.Helper()

	var exit *exec.ExitError
	if err := cmd.Wait(); !errors.As(err, &exit) || exit.String() != "signal: killed" {
		t.Fatalf("the process ended with %v, want SIGKILL", err)
	}
}

// TestAFailedKillIsSentAgain checks that a step of a lost claim ends also when
// the first signal fails.
func TestAFailedKillIsSentAgain(t *testing.T) {
	t.Parallel()

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))

	var kills atomic.Int32

	r.kill = func(pid int, sig syscall.Signal) error {
		if kills.Add(1) == 1 {
			return syscall.EAGAIN
		}

		return syscall.Kill(pid, sig)
	}

	cmd := sleeper(t)
	step := stepOf()
	step.Timeout = protocol.FromStd(20 * time.Second)

	r.markLost()

	if why, _ := r.wait(t.Context(), cmd, &step); why != stopNone {
		t.Errorf("the reason of the stop = %v, want none: the claim is lost", why)
	}

	wantKilled(t, cmd)
}

// TestALostClaimEndsASlowStart checks that a lost claim kills the process while
// the launcher still reads and stores its identity.
func TestALostClaimEndsASlowStart(t *testing.T) {
	t.Parallel()

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	killed := make(chan struct{})

	var once sync.Once

	r.kill = func(pid int, sig syscall.Signal) error {
		once.Do(func() { close(killed) })

		return syscall.Kill(pid, sig)
	}
	// The identity comes only after the kill, or after a long time.
	limit, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	r.processIdent = func(int) (processIdentity, error) {
		select {
		case <-killed:
		case <-limit.Done():
			t.Error("no signal came during the start")
		}

		return processIdentity{}, errClock
	}

	cmd := exec.CommandContext(t.Context(), "sleep", "60")
	cmd.SysProcAttr = sysProcAttr()

	r.markLost()

	if err := r.waitStarted("one", cmd); !errors.Is(err, ErrStepRefused) {
		t.Errorf("waitStarted = %v, want the refusal of a lost claim", err)
	}

	wantKilled(t, cmd)
}

// blockedWriter is a log whose reader stopped.
type blockedWriter struct{ open chan struct{} }

func (b blockedWriter) Write(p []byte) (int, error) {
	<-b.open

	return len(p), nil
}

// TestABlockedLogDoesNotHoldTheLoss checks that the end of the lease counts also
// when the log of the launcher blocks.
func TestABlockedLogDoesNotHoldTheLoss(t *testing.T) {
	t.Parallel()

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	w := blockedWriter{open: make(chan struct{})}
	r.log = slog.New(slog.NewTextHandler(w, nil))
	r.clock = func() (time.Duration, error) { return time.Hour, nil }

	done := make(chan struct{})

	go func() {
		defer close(done)

		r.watchLease(t.Context())
	}()

	limit, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	select {
	case <-r.events:
	case <-limit.Done():
	}

	if !r.isLost() {
		t.Error("the claim is not lost while the log blocks")
	}

	close(w.open)
	<-done
}

// TestAStepOfAnEarlierLauncherEndsWithTheClaim checks that the launcher ends a
// step that an earlier launcher left running before the first renewal, also when
// the server refuses that renewal.
func TestAStepOfAnEarlierLauncherEndsWithTheClaim(t *testing.T) {
	t.Parallel()

	step := stepOf()
	a := assignmentOf("", "")
	a.Steps = []protocol.Step{step}

	tr := &renewTransport{guardTransport: newGuardTransport(), lease: 0, hook: nil}
	r := guardRun(t, tr.guardTransport, a)
	r.cfg.Client.Transport = tr

	cmd := sleeper(t)

	if err := r.store.Store(step.Name, newStartingState(step.Name, guardClock())); err != nil {
		t.Fatalf("store: %v", err)
	}

	if err := r.onStart(step.Name, cmd.Process.Pid); err != nil {
		t.Fatalf("onStart: %v", err)
	}

	if code := r.runPhase(t.Context()); code != launcher.ExitUnreported {
		t.Errorf("runPhase = %d, want %d", code, launcher.ExitUnreported)
	}

	wantKilled(t, cmd)

	if st, err := r.store.Load(step.Name); err != nil || st.State != stepDone || st.Reported {
		t.Errorf("state = %+v, %v, want an end that is not reported", st, err)
	}
}

// TestValidStepNames checks that a name that can leave the directory of the step
// states is dropped alone, without help from the store.
func TestValidStepNames(t *testing.T) {
	t.Parallel()

	names := []string{"plan", "../plan", "", "a/b", "a\x00", "apply"}
	steps := make([]protocol.Step, 0, len(names))

	for _, name := range names {
		var s protocol.Step

		s.Name = name
		steps = append(steps, s)
	}

	if got := validStepNames(steps); !slices.Equal(got, []string{"plan", "apply"}) {
		t.Fatalf("validStepNames = %q, want only plan and apply", got)
	}
}

// signalRun returns a run that records each signal in place of sending it.
func signalRun(t *testing.T) (*phaseRun, *[]syscall.Signal) {
	t.Helper()

	sent := new([]syscall.Signal)
	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	r.kill = func(_ int, sig syscall.Signal) error {
		*sent = append(*sent, sig)

		return nil
	}

	return r, sent
}

// TestACancelAfterTheKillKeepsTheNextKill checks that a cancel that comes after
// the first SIGKILL sends no SIGINT and does not put the next SIGKILL off by the
// grace period.
func TestACancelAfterTheKillKeepsTheNextKill(t *testing.T) {
	t.Parallel()

	r, sent := signalRun(t)
	cmd := exec.CommandContext(t.Context(), "true")
	cmd.Process = &os.Process{Pid: 4242}

	var step protocol.Step

	w := &waiter{r: r, cmd: cmd, step: &step, why: stopNone, kill: nil, killing: false}
	w.killNow()

	next := w.kill
	w.interrupt(stopCanceled)

	if w.kill != next || !slices.Equal(*sent, []syscall.Signal{syscall.SIGKILL}) {
		t.Fatalf("signals = %v, next kill changed = %t; want one SIGKILL and the same timer", *sent, w.kill != next)
	}
}

// TestARefusedStartIsKilledWhenItRuns checks that a process whose start was
// refused before it had a number gets SIGKILL at once, not at the next check.
func TestARefusedStartIsKilledWhenItRuns(t *testing.T) {
	t.Parallel()

	r, sent := signalRun(t)
	w := &startWaiter{r: r, pid: 0, refused: nil}
	w.refuse(ErrStepRefused)

	if len(*sent) != 0 {
		t.Fatalf("signals = %v before the process runs, want none", *sent)
	}

	w.runs(4242)

	if len(*sent) == 0 || (*sent)[0] != syscall.SIGKILL {
		t.Fatalf("signals = %v, want SIGKILL", *sent)
	}
}
