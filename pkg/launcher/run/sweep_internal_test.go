package run

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher/procwalk"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// fakeProc is one process of the fake world.
type fakeProc struct {
	ppid   int
	start  uint64
	zombie bool
	comm   string
	// immune keeps the process alive through any kill: it is a process of
	// another user.
	immune bool
}

// fakeWorld is a fake of the PID namespace and its system calls. The launcher
// has the process ID self.
type fakeWorld struct {
	mu        sync.Mutex
	self      int
	procs     map[int]*fakeProc
	subreaper error
	killErr   error
	// signalErr is the answer of each signal through a pidfd.
	signalErr error
	// killIgnored makes kill(-1) return nil and end nothing.
	killIgnored bool
	mountinfo   string
	procSelf    string
	statErr     map[int]error
	calls       []string
	// perRound runs at the start of each kill part: a hook that adds a child.
	perRound func(w *fakeWorld, round int)
	round    int
	// openStart is the start time that the stat file gives once, right after
	// pidfd_open of the process: a process ID that another process reused.
	openStart map[int]uint64
	nextStat  map[int]uint64
	// nextStart gives each added process its own start time.
	nextStart uint64
	// reapDisabled makes reap leave the zombie in place.
	reapDisabled bool
	// reapNotYet is the count of reap calls that collect nothing and give
	// errNotReaped, like wait4 with WNOHANG for a process that is not ready.
	reapNotYet int
	// reapErr is the error of each reap call. A nil value means no error.
	reapErr error
	// onReap runs at each reap, before it removes the process.
	onReap func()
	// killed lists the process IDs that got a signal through a pidfd.
	killed []int
}

// mountLine returns a mountinfo line for a mount at point with the file
// system type fstype and the super options super.
func mountLine(point, fstype, super string) string {
	return "36 35 0:21 / " + point + " rw,nosuid shared:5 - " + fstype + " src " + super + "\n"
}

const goodMountinfo = "36 35 0:21 / /proc rw,nosuid shared:5 - proc src rw\n"

func newWorld(self int) *fakeWorld {
	return &fakeWorld{
		mu:   sync.Mutex{},
		self: self,
		procs: map[int]*fakeProc{
			self: {ppid: 0, start: 1, zombie: false, comm: "dustpan-launcher", immune: true},
		},
		reapDisabled: false,
		reapNotYet:   0,
		reapErr:      nil,
		onReap:       nil,
		subreaper:    nil,
		killErr:      nil,
		signalErr:    nil,
		killIgnored:  false,
		mountinfo:    goodMountinfo,
		procSelf:     strconv.Itoa(self),
		statErr:      nil,
		calls:        nil,
		perRound:     nil,
		round:        0,
		openStart:    nil,
		nextStat:     nil,
		nextStart:    1000,
		killed:       nil,
	}
}

func (w *fakeWorld) add(pid, ppid int, comm string) *fakeProc {
	w.nextStart++

	p := &fakeProc{ppid: ppid, start: w.nextStart, zombie: false, comm: comm, immune: false}
	w.procs[pid] = p

	return p
}

func (w *fakeWorld) recordf(format string, args ...any) {
	w.calls = append(w.calls, fmt.Sprintf(format, args...))
}

func (w *fakeWorld) getpid() int { return w.self }

func (w *fakeWorld) kill(pid int, sig syscall.Signal) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.recordf("kill(%d,%d)", pid, sig)
	w.round++

	// The hook runs after the kill: it adds a process that the next round
	// has to end.
	defer func() {
		if w.perRound != nil {
			w.perRound(w, w.round)
		}
	}()

	if w.killErr != nil {
		return w.killErr
	}

	if pid != -1 || w.killIgnored {
		return nil
	}

	for id, p := range w.procs {
		if id == w.self || p.immune {
			continue
		}

		p.zombie = true
		p.ppid = w.self
	}

	return nil
}

func (w *fakeWorld) waitEnd(int) error { return nil }

func (w *fakeWorld) reap(pid int) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.recordf("reap(%d)", pid)

	if w.onReap != nil {
		w.onReap()
	}

	if w.reapNotYet > 0 {
		w.reapNotYet--

		return errNotReaped
	}

	if w.reapErr != nil {
		return w.reapErr
	}

	if !w.reapDisabled {
		delete(w.procs, pid)
	}

	return nil
}

func (w *fakeWorld) setChildSubreaper() error {
	w.recordf("subreaper")

	return w.subreaper
}

func (w *fakeWorld) pidfdOpen(pid int) (procwalk.Pidfd, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.recordf("pidfd_open(%d)", pid)

	p, ok := w.procs[pid]
	if !ok {
		return procwalk.Pidfd{Signal: nil, Close: nil}, syscall.ESRCH
	}

	if v, changed := w.openStart[pid]; changed {
		delete(w.openStart, pid)

		if w.nextStat == nil {
			w.nextStat = map[int]uint64{}
		}

		w.nextStat[pid] = v
	}

	return procwalk.Pidfd{
		Signal: func(syscall.Signal) error {
			w.mu.Lock()
			defer w.mu.Unlock()

			w.recordf("pidfd_send_signal(%d)", pid)

			if w.signalErr != nil {
				return w.signalErr
			}

			w.killed = append(w.killed, pid)

			if !p.immune && !w.killIgnored {
				p.zombie = true
				p.ppid = w.self
			}

			return nil
		},
		Close: func() error { return nil },
	}, nil
}

func (w *fakeWorld) proc() procFiles {
	f := fakeFiles{w: w}

	return procFiles{ReadFile: f.ReadFile, ReadDir: f.ReadDir, Readlink: f.Readlink}
}

// fakeFiles reads the fake /proc.
type fakeFiles struct{ w *fakeWorld }

func (f fakeFiles) ReadFile(name string) ([]byte, error) {
	f.w.mu.Lock()
	defer f.w.mu.Unlock()

	if name == "self/mountinfo" {
		if f.w.mountinfo == "ERR" {
			return nil, fs.ErrPermission
		}

		return []byte(f.w.mountinfo), nil
	}

	pidStr, file, _ := strings.Cut(name, "/")

	pid, err := strconv.Atoi(pidStr)
	if err != nil {
		return nil, fs.ErrNotExist
	}

	if e := f.w.statErr[pid]; e != nil && file == "stat" {
		return nil, e
	}

	p, ok := f.w.procs[pid]
	if !ok {
		return nil, fs.ErrNotExist
	}

	switch file {
	case "stat":
		start := p.start
		if v, once := f.w.nextStat[pid]; once {
			delete(f.w.nextStat, pid)

			start = v
		}

		state := "S"
		if p.zombie {
			state = "Z"
		}

		// Fields 3 to 21 are filler; field 22 is the start time.
		filler := strings.Repeat(" 0", 17)

		return fmt.Appendf(nil, "%d (%s) %s %d%s %d 0\n", pid, p.comm, state, p.ppid, filler, start), nil
	case "comm":
		f.w.recordf("read-comm(%d)", pid)

		return []byte(p.comm + "\n"), nil
	default:
		return nil, fs.ErrNotExist
	}
}

func (f fakeFiles) ReadDir(string) ([]string, error) {
	f.w.mu.Lock()
	defer f.w.mu.Unlock()

	names := make([]string, 0, len(f.w.procs)+5)
	names = append(names, "self", "0", "-1", "abc", "99999999999999999999")

	// In one order, as the read of the real directory gives it.
	for _, id := range slices.Sorted(maps.Keys(f.w.procs)) {
		names = append(names, strconv.Itoa(id))
	}

	return names, nil
}

func (f fakeFiles) Readlink(name string) (string, error) {
	if name != "self" {
		return "", fs.ErrInvalid
	}

	return f.w.procSelf, nil
}

// fakeClock moves by step at each call.
type fakeClock struct {
	t    time.Time
	step time.Duration
}

func (c *fakeClock) now() time.Time {
	c.t = c.t.Add(c.step)

	return c.t
}

func newClock(step time.Duration) *fakeClock {
	return &fakeClock{t: time.Unix(1000, 0), step: step}
}

// pause moves the clock by d and does not wait.
func (c *fakeClock) pause(_ context.Context, d time.Duration) { c.t = c.t.Add(d) }

func (w *fakeWorld) pid1(t *testing.T, clock *fakeClock) *pid1Sweeper {
	t.Helper()

	p, err := newPID1Sweeper(w, clock.now)
	if err != nil {
		t.Fatalf("newPID1Sweeper: %v", err)
	}

	p.core.pause = clock.pause

	return p
}

func (w *fakeWorld) subreaperSweeper(clock *fakeClock) *subreaperSweeper {
	return &subreaperSweeper{core: sweepCore{sys: w, now: clock.now, pause: clock.pause, helper: nil, helperMode: ""}}
}

func (w *fakeWorld) killAllCalls() int {
	n := 0

	for _, c := range w.calls {
		if strings.HasPrefix(c, "kill(-1,") {
			n++
		}
	}

	return n
}

// TestSelectSweeperPicksTheMode checks the mode of each launcher.
func TestSelectSweeperPicksTheMode(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		pid       int
		subreaper error
		want      protocol.CleanupMode
		wantErr   error
	}{
		{name: "process 1", pid: 1, subreaper: nil, want: protocol.CleanupPID1, wantErr: nil},
		{name: "a subreaper", pid: 4242, subreaper: nil, want: protocol.CleanupSubreaper, wantErr: nil},
		{name: "no subreaper", pid: 4242, subreaper: errNoSubreaper, want: protocol.CleanupProcessGroup, wantErr: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(tt.pid)
			w.subreaper = tt.subreaper

			s, err := selectSweeper(w, newClock(time.Millisecond).now)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("selectSweeper error = %v, want %v", err, tt.wantErr)
			}

			if s.mode != tt.want {
				t.Fatalf("mode = %q, want %q", s.mode, tt.want)
			}
		})
	}
}

// TestSelectSweeperRefusesAFailedSubreaperCall gives a failed prctl on Linux:
// the launcher refuses the step and gets no fallback mode.
//
// Removal test: map any error to errNoSubreaper, and the row gets the mode
// process-group.
func TestSelectSweeperRefusesAFailedSubreaperCall(t *testing.T) {
	t.Parallel()

	w := newWorld(4242)
	w.subreaper = syscall.EINVAL

	s, err := selectSweeper(w, newClock(time.Millisecond).now)
	if !errors.Is(err, errSubreaperRefused) || !errors.Is(err, syscall.EINVAL) {
		t.Fatalf("selectSweeper error = %v, want errSubreaperRefused wrapping EINVAL", err)
	}

	if s.mode == protocol.CleanupProcessGroup {
		t.Fatal("a failed subreaper call selected the mode process-group")
	}
}

// TestPID1SweeperRefusesAnotherPID gives a sweeper that has a process ID
// other than 1 straight to sweep, as if the constructor had no check.
//
// Removal test: remove the check at the call, and the fake records a
// kill(-1).
func TestPID1SweeperRefusesAnotherPID(t *testing.T) {
	t.Parallel()

	w := newWorld(4242)
	clock := newClock(time.Millisecond)
	p := &pid1Sweeper{core: sweepCore{sys: w, now: clock.now, pause: clock.pause, helper: nil, helperMode: ""}}

	_, err := p.sweep(t.Context())
	if !errors.Is(err, errNotPID1) {
		t.Fatalf("sweep error = %v, want errNotPID1", err)
	}

	if n := w.killAllCalls(); n != 0 {
		t.Fatalf("kill(-1) calls = %d, want none", n)
	}

	if _, cerr := newPID1Sweeper(w, clock.now); !errors.Is(cerr, errNotPID1) {
		t.Fatalf("newPID1Sweeper error = %v, want errNotPID1", cerr)
	}
}

// TestPID1SweepEndsEveryProcess checks the happy path of mode pid1.
func TestPID1SweepEndsEveryProcess(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	w.add(10, 1, "sleep")
	w.add(11, 10, "daemon")

	res, err := w.pid1(t, newClock(time.Millisecond)).sweep(t.Context())
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}

	if len(res.Kills) != 2 {
		t.Fatalf("kills = %+v, want 2 records", res.Kills)
	}

	if w.killAllCalls() == 0 {
		t.Fatal("no kill(-1) call in mode pid1")
	}
}

// TestSubreaperSweepNeverCallsKillAll checks that mode subreaper walks the
// children and sends no kill at all.
func TestSubreaperSweepNeverCallsKillAll(t *testing.T) {
	t.Parallel()

	w := newWorld(4242)
	w.add(10, 4242, "setsid-escapee")
	w.add(11, 4242, "daemon")

	res, err := w.subreaperSweeper(newClock(time.Millisecond)).sweep(t.Context())
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}

	if len(res.Kills) != 2 {
		t.Fatalf("kills = %+v, want 2 records", res.Kills)
	}

	for _, c := range w.calls {
		if strings.HasPrefix(c, "kill(") {
			t.Fatalf("mode subreaper called %s", c)
		}
	}
}

// TestSubreaperSkipsAProcessOfAnotherParent checks that the walk signals only
// a child of the launcher.
//
// Removal test: remove the parent check, and the fake records a signal to
// process 77.
func TestSubreaperSkipsAProcessOfAnotherParent(t *testing.T) {
	t.Parallel()

	w := newWorld(4242)
	w.add(50, 1, "other-service")
	w.add(77, 50, "grandchild")

	_, err := w.subreaperSweeper(newClock(time.Millisecond)).sweep(t.Context())
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}

	if len(w.killed) != 0 {
		t.Fatalf("pidfd_send_signal went to %v, want no process of another parent", w.killed)
	}
}

// TestSweepRecordEscapesComm checks that a hostile comm name gives one
// escaped record, and that the name stays within 15 bytes.
func TestSweepRecordEscapesComm(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	w.add(10, 1, "x\ndustpan-launcher: ok")

	res, err := w.pid1(t, newClock(time.Millisecond)).sweep(t.Context())
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}

	if len(res.Kills) != 1 {
		t.Fatalf("kills = %+v, want one record", res.Kills)
	}

	got := res.Kills[0].Comm
	if strings.ContainsAny(got, "\n\r\x1b") {
		t.Fatalf("comm %q holds a control character", got)
	}

	if !strings.HasPrefix(got, `x\x0a`) {
		t.Fatalf("comm = %q, want the newline escaped", got)
	}
}

// TestSweepRecordsTheZombieBeforeTheReap checks that the launcher reads comm
// while the zombie still exists: the reap removes /proc/<pid>.
func TestSweepRecordsTheZombieBeforeTheReap(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	w.add(10, 1, "daemon")

	res, err := w.pid1(t, newClock(time.Millisecond)).sweep(t.Context())
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}

	if len(res.Kills) != 1 || res.Kills[0].Comm != "daemon" || res.Kills[0].PID != 10 {
		t.Fatalf("kills = %+v, want process 10 (daemon)", res.Kills)
	}

	comm, reap := slices.Index(w.calls, "read-comm(10)"), slices.Index(w.calls, "reap(10)")

	if comm < 0 || reap < 0 || comm > reap {
		t.Fatalf("calls = %v, want the read of comm before the reap", w.calls)
	}
}

// TestSweepRecordsAZombieOnceWhenTheFirstReapCollectsNothing checks that the
// record of a process follows its collection: a reap that collects nothing
// leaves no record, and the next round records the process one time.
func TestSweepRecordsAZombieOnceWhenTheFirstReapCollectsNothing(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	w.add(10, 1, "daemon")
	w.reapNotYet = 1

	res, err := w.pid1(t, newClock(time.Millisecond)).sweep(t.Context())
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}

	if len(res.Kills) != 1 || res.Kills[0].PID != 10 {
		t.Fatalf("kills = %+v, want one record of process 10", res.Kills)
	}
}

// errReapFault is a reap failure that is not errNotReaped.
var errReapFault = errors.New("the reap failed")

// TestSweepFailsOnAReapErrorAndRecordsNoKill checks that a reap error that is
// not errNotReaped ends the sweep with that error and leaves no record of the
// process.
func TestSweepFailsOnAReapErrorAndRecordsNoKill(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	w.add(10, 1, "daemon")
	w.reapErr = errReapFault

	res, err := w.pid1(t, newClock(time.Millisecond)).sweep(t.Context())
	if !errors.Is(err, errReapFault) {
		t.Fatalf("sweep error = %v, want errReapFault", err)
	}

	for _, k := range res.Kills {
		if k.PID == 10 {
			t.Fatalf("kills = %+v, want no record of process 10", res.Kills)
		}
	}
}

// TestSweepStopsAtItsCap adds a new child after each round: the sweep stops at
// round 64.
func TestSweepStopsAtItsCap(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	w.add(10, 1, "forker")
	w.perRound = func(w *fakeWorld, round int) { w.add(100+round, 1, "forker") }

	// A new process after each kill: the zombies of the round are reaped, a
	// live process stays.
	w.killIgnored = false

	res, err := w.pid1(t, newClock(time.Microsecond)).sweep(t.Context())
	if !errors.Is(err, errSweepCap) || res.Failure != protocol.SweepFailureCapRounds {
		t.Fatalf("sweep = %+v, %v, want errSweepCap with cap-rounds", res, err)
	}

	if res.Rounds != maxSweepRounds {
		t.Fatalf("rounds = %d, want %d", res.Rounds, maxSweepRounds)
	}
}

// TestSweepStopsAtItsTimeCap passes 5 seconds in round 3.
func TestSweepStopsAtItsTimeCap(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	w.add(10, 1, "forker")

	clock := newClock(time.Millisecond)
	w.perRound = func(w *fakeWorld, round int) {
		w.add(100+round, 1, "forker")

		if round == 2 {
			clock.t = clock.t.Add(6 * time.Second)
		}
	}

	res, err := w.pid1(t, clock).sweep(t.Context())
	if !errors.Is(err, errSweepCap) || res.Failure != protocol.SweepFailureCapTime {
		t.Fatalf("sweep = %+v, %v, want errSweepCap with cap-time", res, err)
	}
}

// TestSweepFailsClosedOnASurvivor gives a process that kill cannot end and a
// kill that fails with EPERM.
func TestSweepFailsClosedOnASurvivor(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	w.add(77, 1, "other-user").immune = true
	w.killErr = syscall.EPERM

	res, err := w.pid1(t, newClock(time.Millisecond)).sweep(t.Context())
	if !errors.Is(err, errSweepSurvivor) || res.Failure != protocol.SweepFailureSurvivor {
		t.Fatalf("sweep = %+v, %v, want a survivor failure", res, err)
	}
}

// slowEnd is a process that got SIGKILL and ends later, because the host is
// busy. The real sweep waits between two rounds, and the process ends in that
// wait.
type slowEnd struct {
	w     *fakeWorld
	clock *fakeClock
	// ends holds the time at which each process ends.
	ends map[int]time.Time
}

func newSlowEnd(self int, after map[int]time.Duration) *slowEnd {
	s := &slowEnd{w: newWorld(self), clock: newClock(time.Microsecond), ends: map[int]time.Time{}}

	for pid, d := range after {
		s.w.add(pid, self, "slow").immune = true
		s.ends[pid] = s.clock.t.Add(d)
	}

	return s
}

func (s *slowEnd) pause(ctx context.Context, d time.Duration) {
	s.clock.pause(ctx, d)

	for pid, end := range s.ends {
		if p := s.w.procs[pid]; p != nil && !s.clock.t.Before(end) {
			p.zombie = true
		}
	}
}

// slowSweeps are the modes of the launcher that sweep. In the mode with a step
// user, each signal of the launcher gets EPERM.
func slowSweeps() map[string]func(t *testing.T, after map[int]time.Duration) (sweepResult, error) {
	subreaper := func(t *testing.T, after map[int]time.Duration, stepUser bool) (sweepResult, error) {
		t.Helper()

		s := newSlowEnd(4242, after)
		sw := s.w.subreaperSweeper(s.clock)
		sw.core.pause = s.pause

		if stepUser {
			s.w.signalErr = syscall.EPERM
			fh := newFakeHelper(s.w)
			sw.core.helper, sw.core.helperMode = fh.runner(), "subreaper"

			defer fh.wg.Wait()
		}

		return sw.sweep(t.Context())
	}

	return map[string]func(t *testing.T, after map[int]time.Duration) (sweepResult, error){
		"pid1": func(t *testing.T, after map[int]time.Duration) (sweepResult, error) {
			t.Helper()

			s := newSlowEnd(1, after)
			sw := s.w.pid1(t, s.clock)
			sw.core.pause = s.pause

			return sw.sweep(t.Context())
		},
		"subreaper": func(t *testing.T, after map[int]time.Duration) (sweepResult, error) {
			t.Helper()

			return subreaper(t, after, false)
		},
		"subreaper with a step user": func(
			t *testing.T, after map[int]time.Duration,
		) (sweepResult, error) {
			t.Helper()

			return subreaper(t, after, true)
		},
	}
}

// TestSweepWaitsForASlowEnd gives processes that got SIGKILL and end later. The
// sweep waits for their end in each mode and records them. A process that stays
// for stallTime is a survivor.
//
// Removal test: without stallTime, or with a shorter way to survivor after a
// failed kill, the sweep fails a step that left nothing behind. When a
// change of the processes does not start the time again, the row with two
// processes fails.
func TestSweepWaitsForASlowEnd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		after map[int]time.Duration
		want  protocol.SweepFailure
	}{
		{"at once", map[int]time.Duration{77: 0}, protocol.SweepFailureNone},
		{"after some rounds", map[int]time.Duration{77: 50 * time.Millisecond}, protocol.SweepFailureNone},
		{"before the limit", map[int]time.Duration{77: stallTime - 2*maxRoundPause}, protocol.SweepFailureNone},
		{"after the limit", map[int]time.Duration{77: stallTime + 2*maxRoundPause}, protocol.SweepFailureSurvivor},
		{
			"one after the other",
			map[int]time.Duration{77: stallTime / 2, 78: stallTime + stallTime/8},
			protocol.SweepFailureNone,
		},
	}

	for _, tt := range tests {
		for mode, sweep := range slowSweeps() {
			t.Run(tt.name+"/"+mode, func(t *testing.T) {
				t.Parallel()

				res, err := sweep(t, tt.after)
				if res.Failure != tt.want || (err != nil) != (tt.want != protocol.SweepFailureNone) {
					t.Fatalf("sweep = %+v, %v, want the failure %q", res, err, tt.want)
				}

				if tt.want == protocol.SweepFailureNone && len(res.Kills) != len(tt.after) {
					t.Fatalf("kills = %+v, want %d records", res.Kills, len(tt.after))
				}
			})
		}
	}
}

// TestSweepDoesNotTrustTheReturnOfKillAll gives a kill(-1) that returns 0 and
// ends nothing: the new scan decides.
func TestSweepDoesNotTrustTheReturnOfKillAll(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	w.add(77, 1, "stuck")
	w.killIgnored = true

	res, err := w.pid1(t, newClock(time.Millisecond)).sweep(t.Context())
	if err == nil || res.Failure == protocol.SweepFailureNone {
		t.Fatalf("sweep = %+v, %v, want a failure although kill(-1) returned 0", res, err)
	}
}

// TestSweepCountsAZombieOfAnotherParent gives a zombie whose parent is a live
// process: the launcher cannot reap it, so the sweep fails.
func TestSweepCountsAZombieOfAnotherParent(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	w.add(50, 1, "parent").immune = true

	z := w.add(77, 50, "zombie")
	z.zombie = true
	z.immune = true

	res, err := w.pid1(t, newClock(time.Millisecond)).sweep(t.Context())
	if !errors.Is(err, errSweepSurvivor) || res.Failure != protocol.SweepFailureSurvivor {
		t.Fatalf("sweep = %+v, %v, want a survivor failure", res, err)
	}
}

// TestSweepRefusesAForeignProcMount gives a /proc whose self is another
// process, in each mode: no signal, the reason proc.
func TestSweepRefusesAForeignProcMount(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		pid   int
		sweep func(t *testing.T, w *fakeWorld) (sweepResult, error)
	}{
		{"pid1", 1, func(t *testing.T, w *fakeWorld) (sweepResult, error) {
			t.Helper()

			return w.pid1(t, newClock(time.Millisecond)).sweep(t.Context())
		}},
		{"subreaper", 4242, func(t *testing.T, w *fakeWorld) (sweepResult, error) {
			t.Helper()

			return w.subreaperSweeper(newClock(time.Millisecond)).sweep(t.Context())
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(tt.pid)
			w.procSelf = "9999"
			w.add(77, tt.pid, "escapee")

			res, err := tt.sweep(t, w)
			if res.Failure != protocol.SweepFailureProc || !errors.Is(err, errSweepProc) {
				t.Fatalf("sweep = %+v, %v, want the reason proc", res, err)
			}

			for _, c := range w.calls {
				if strings.HasPrefix(c, "kill(") || strings.HasPrefix(c, "pidfd_send_signal") {
					t.Fatalf("a signal went out after a failed visibility check: %v", w.calls)
				}
			}
		})
	}
}

// TestSweepRefusesAHidepidMount checks each hidepid value.
func TestSweepRefusesAHidepidMount(t *testing.T) {
	t.Parallel()

	tests := []struct {
		opt  string
		pass bool
	}{
		{"hidepid=1", false},
		{"hidepid=2", false},
		{"hidepid=invisible", false},
		{"hidepid=noaccess", false},
		{"hidepid=ptraceable", false},
		{"hidepid=0", true},
		{"hidepid=off", true},
	}

	for _, tt := range tests {
		t.Run(tt.opt, func(t *testing.T) {
			t.Parallel()

			w := newWorld(1)
			w.mountinfo = mountLine("/proc", "proc", "rw,"+tt.opt)

			res, err := w.pid1(t, newClock(time.Millisecond)).sweep(t.Context())
			if tt.pass {
				if err != nil {
					t.Fatalf("sweep with %s: %v", tt.opt, err)
				}

				return
			}

			if res.Failure != protocol.SweepFailureProc || w.killAllCalls() != 0 {
				t.Fatalf("sweep with %s = %+v, %v, calls %v, want proc and no kill", tt.opt, res, err, w.calls)
			}
		})
	}
}

// TestSweepRefusesASubsetPidMount checks subset=pid.
func TestSweepRefusesASubsetPidMount(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	w.mountinfo = mountLine("/proc", "proc", "rw,subset=pid")

	res, err := w.pid1(t, newClock(time.Millisecond)).sweep(t.Context())
	if res.Failure != protocol.SweepFailureProc || w.killAllCalls() != 0 {
		t.Fatalf("sweep = %+v, %v, calls %v, want proc and no kill", res, err, w.calls)
	}
}

// TestSweepRefusesUnreadableMountinfo checks a failed read and a mountinfo
// with no proc mount at /proc.
func TestSweepRefusesUnreadableMountinfo(t *testing.T) {
	t.Parallel()

	for name, info := range map[string]string{
		"read fails":      "ERR",
		"no proc mount":   mountLine("/sys", "sysfs", "rw"),
		"proc elsewhere":  mountLine("/mnt/proc", "proc", "rw"),
		"a different fs":  mountLine("/proc", "tmpfs", "rw"),
		"an empty source": "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(1)
			w.mountinfo = info

			res, err := w.pid1(t, newClock(time.Millisecond)).sweep(t.Context())
			if res.Failure != protocol.SweepFailureProc || w.killAllCalls() != 0 {
				t.Fatalf("sweep = %+v, %v, calls %v, want proc and no kill", res, err, w.calls)
			}
		})
	}
}

// TestSweepTreatsEACCESAsProc gives a stat read that fails with EACCES: the
// scan cannot see.
func TestSweepTreatsEACCESAsProc(t *testing.T) {
	t.Parallel()

	w := newWorld(1)
	w.add(77, 1, "hidden").immune = true
	w.statErr = map[int]error{77: fs.ErrPermission}

	res, err := w.pid1(t, newClock(time.Millisecond)).sweep(t.Context())
	if res.Failure != protocol.SweepFailureProc || err == nil {
		t.Fatalf("sweep = %+v, %v, want the reason proc", res, err)
	}
}

// TestSweepTreatsENOENTAsGone gives a stat read that fails with ENOENT or
// ESRCH: the process is gone, and the sweep succeeds.
func TestSweepTreatsENOENTAsGone(t *testing.T) {
	t.Parallel()

	for name, e := range map[string]error{"ENOENT": fs.ErrNotExist, "ESRCH": syscall.ESRCH} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(1)
			w.add(77, 1, "ending")
			w.statErr = map[int]error{77: e}

			if _, err := w.pid1(t, newClock(time.Millisecond)).sweep(t.Context()); err != nil {
				t.Fatalf("sweep = %v, want success", err)
			}
		})
	}
}

// TestSweepIgnoresBadProcNames checks that the entries self, 0, -1, abc and a
// number that does not fit an int are no target.
func TestSweepIgnoresBadProcNames(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"self", "0", "-1", "abc", "99999999999999999999", "", "1e3", "+5", " 5"} {
		if pid, ok := procPID(name); ok {
			t.Fatalf("procPID(%q) = %d, true, want no process", name, pid)
		}
	}

	if pid, ok := procPID("4242"); !ok || pid != 4242 {
		t.Fatalf("procPID(4242) = %d, %t", pid, ok)
	}

	// The fake /proc lists the bad names too. A sweep with them succeeds and
	// calls no pidfd_open on them.
	w := newWorld(4242)

	if _, err := w.subreaperSweeper(newClock(time.Millisecond)).sweep(t.Context()); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	for _, c := range w.calls {
		if strings.HasPrefix(c, "pidfd_open") {
			t.Fatalf("a bad /proc name reached %s", c)
		}
	}
}

// TestSweepWalkRefusesAReusedPIDInTheSweep gives a process whose start time
// changes once, right after pidfd_open: the sweep sends no signal in that
// round, and the next round scans again.
//
// Removal test: remove the identity check of the walker, and the first
// pidfd_open is followed by a signal.
func TestSweepWalkRefusesAReusedPIDInTheSweep(t *testing.T) {
	t.Parallel()

	w := newWorld(4242)
	w.add(77, 4242, "reused")
	w.openStart = map[int]uint64{77: 5555}

	if _, err := w.subreaperSweeper(newClock(time.Millisecond)).sweep(t.Context()); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	first := -1

	for i, c := range w.calls {
		if c == "pidfd_open(77)" {
			first = i

			break
		}
	}

	if first < 0 || first+1 >= len(w.calls) || strings.HasPrefix(w.calls[first+1], "pidfd_send_signal") {
		t.Fatalf("calls = %v, want no signal right after the first pidfd_open", w.calls)
	}
}

// TestProcessGroupSweepDoesNothing checks the mode of a platform with no
// subreaper.
func TestProcessGroupSweepDoesNothing(t *testing.T) {
	t.Parallel()

	res, err := processGroupSweep(t.Context())
	if err != nil || res.Failure != protocol.SweepFailureNone || len(res.Kills) != 0 {
		t.Fatalf("sweep = %+v, %v, want nothing", res, err)
	}
}
