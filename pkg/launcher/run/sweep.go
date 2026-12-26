package run

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"syscall"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher/procwalk"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// The bound of one sweep: at most maxSweepRounds rounds and at most
// maxSweepTime. At the bound, the sweep fails closed.
const (
	maxSweepRounds = 64
	maxSweepTime   = 5 * time.Second
	// maxComm is the longest comm name in a record. The kernel keeps 15 bytes.
	maxComm = 15
	// stallTime is the time for which the rounds leave the same processes, before
	// the sweep gives up. The kernel ends a killed process only when that process
	// gets CPU time, and on a busy host this can take longer than many rounds. It
	// is less than maxSweepTime, so that the reason names a survivor.
	stallTime = 4 * time.Second
	// statStartField is the index of the start time (field 22 of the stat
	// file) in the fields after the comm name, which begin at field 3.
	statStartField = 19
	// roundPause is the wait between two rounds. It doubles with each round that
	// leaves the same processes, up to maxRoundPause.
	roundPause    = 5 * time.Millisecond
	maxRoundPause = 100 * time.Millisecond
)

// Errors of the sweep.
var (
	// errNotPID1 reports a kill(-1) that the launcher refuses because its
	// process ID is not 1.
	errNotPID1 = errors.New("the launcher is not process 1")
	// errNoSubreaper reports a platform with no child subreaper flag. Only
	// this error selects the mode process-group.
	errNoSubreaper = errors.New("the platform has no child subreaper flag")
	// errSubreaperRefused reports a failed call that sets the child subreaper
	// flag on Linux. The launcher refuses the first step.
	errSubreaperRefused = errors.New("the launcher could not set the child subreaper flag")
	// errSweepCap reports a sweep that reached its cap of rounds or time.
	errSweepCap = errors.New("the process sweep reached its cap")
	// errSweepSurvivor reports a sweep that left a process that it cannot end.
	errSweepSurvivor = errors.New("the process sweep left a process")
	// errSweepProc reports a scan that cannot see every process.
	errSweepProc = errors.New("the process sweep cannot see every process of the step")
	// errProcView reports a /proc that hides a process or lies about self.
	errProcView = errors.New("the proc file system hides a process")
	// errNotReaped reports a zombie that the wait call did not collect yet. The
	// next round collects it, and the sweep records it then.
	errNotReaped = errors.New("the zombie is not ready to collect")
	// errProcStat reports a stat file that the launcher cannot read.
	errProcStat = errors.New("the stat file of a process is not valid")
)

// procFiles reads the /proc of the PID namespace of the launcher. The Linux
// implementation reads through an *os.Root. It is a struct of functions, so
// that a function that returns it needs no interface type.
type procFiles struct {
	// ReadFile reads the file name below /proc.
	ReadFile func(name string) ([]byte, error)
	// ReadDir returns the entry names of the directory name below /proc.
	ReadDir func(name string) ([]string, error)
	// Readlink returns the target of the link name below /proc.
	Readlink func(name string) (string, error)
}

// procSys holds the system calls of the sweep. The tests give a fake.
type procSys interface {
	getpid() int
	// kill sends sig to pid. Only pid1Sweeper calls it with -1.
	kill(pid int, sig syscall.Signal) error
	// reap collects the zombie child pid (wait4 with WNOHANG).
	reap(pid int) error
	// waitEnd returns when process pid has ended, and leaves it as a zombie:
	// it does not reap it. The launcher kills the group of the step before
	// it reaps the step process.
	waitEnd(pid int) error
	// setChildSubreaper sets PR_SET_CHILD_SUBREAPER. It returns
	// errNoSubreaper on a platform that has no such flag.
	setChildSubreaper() error
	// pidfdOpen opens a handle of process pid.
	pidfdOpen(pid int) (procwalk.Pidfd, error)
	// proc returns the /proc of the namespace.
	proc() procFiles
}

// SweepKill is one process that a sweep ended.
type SweepKill struct {
	// PID is the process ID.
	PID int
	// Comm is the comm name, at most 15 bytes, with control characters
	// escaped.
	Comm string
}

// sweepResult is the result of one sweep.
type sweepResult struct {
	// Kills holds one record for each process that the sweep ended.
	Kills []SweepKill
	// Failure is the reason of a failed sweep, or empty.
	Failure protocol.SweepFailure
	// Rounds is the number of rounds that ran.
	Rounds int
	// Detail names the failure for the log, for example the count of
	// processes that stayed.
	Detail string
}

// sweeper ends the processes that a step left. It is a struct of functions:
// forbidigo and ireturn read a struct better than an interface that a
// constructor returns.
type sweeper struct {
	// mode is the cleanup mode that the launcher records.
	mode protocol.CleanupMode
	// sweep ends the processes that a step left and proves it with a scan.
	sweep func(ctx context.Context) (sweepResult, error)
	// setHelper gives the sweeper the runner of the sweep helper. It is nil
	// in mode process-group, which has no sweep.
	setHelper func(h *helperRunner)
}

// sleepCtx waits for d or for the end of ctx.
func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()

	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

// procEntry is one process of a scan.
type procEntry struct {
	pid    int
	ppid   int
	start  uint64
	zombie bool
}

// sweepCore holds the parts that the sweepers share.
type sweepCore struct {
	sys procSys
	now func() time.Time
	// pause waits between two rounds, so that a process that got SIGKILL has
	// time to end. A test replaces it.
	pause func(ctx context.Context, d time.Duration)
	// helper runs the sweep helper of a separate step user in each round, after
	// the kill of the launcher. It is nil when the steps run as the launcher
	// user, so that no helper starts.
	helper *helperRunner
	// helperMode is the argument list of the helper: "pid1" or "subreaper".
	helperMode string
}

// pid1Sweeper ends every process of the PID namespace. Only its constructor
// makes a value, and it is the only code that calls kill(-1).
type pid1Sweeper struct {
	core sweepCore
}

// newPID1Sweeper returns the sweeper of mode pid1, or errNotPID1.
func newPID1Sweeper(sys procSys, now func() time.Time) (*pid1Sweeper, error) {
	if sys.getpid() != 1 {
		return nil, errNotPID1
	}

	return &pid1Sweeper{core: sweepCore{sys: sys, now: now, pause: sleepCtx, helper: nil, helperMode: ""}}, nil
}

func (p *pid1Sweeper) asSweeper() sweeper {
	p.core.helperMode = "pid1"

	return sweeper{mode: protocol.CleanupPID1, sweep: p.sweep, setHelper: func(h *helperRunner) { p.core.helper = h }}
}

func (p *pid1Sweeper) sweep(ctx context.Context) (sweepResult, error) {
	return p.core.run(ctx, func() error {
		// Defense in depth: the constructor checks the process ID too; this
		// check stays so that a value made in a test, or a launcher that is
		// not process 1 any more, never sends kill(-1).
		if p.core.sys.getpid() != 1 {
			return errNotPID1
		}

		err := p.core.sys.kill(-1, syscall.SIGKILL)
		if err == nil || errors.Is(err, syscall.ESRCH) {
			return nil
		}

		return fmt.Errorf("signal every process of the namespace: %w", err)
	}, func(e procEntry, self int) bool { return e.pid != self })
}

// subreaperSweeper ends the processes below the launcher. It never calls
// kill(-1).
type subreaperSweeper struct {
	core sweepCore
}

func (s *subreaperSweeper) asSweeper() sweeper {
	s.core.helperMode = "subreaper"

	return sweeper{
		mode: protocol.CleanupSubreaper, sweep: s.sweep, setHelper: func(h *helperRunner) { s.core.helper = h },
	}
}

func (s *subreaperSweeper) sweep(ctx context.Context) (sweepResult, error) {
	self := s.core.sys.getpid()
	walker := procwalk.New(procSysWalk{sys: s.core.sys})

	return s.core.run(ctx, func() error {
		entries, err := s.core.scan()
		if err != nil {
			return err
		}

		for _, e := range entries {
			// Authorize at the point of use: only a child of the launcher is a
			// target. A process of another parent is not below the launcher.
			if e.ppid != self || e.zombie {
				continue
			}

			if kerr := walker.Kill(e.pid, e.start); kerr != nil &&
				!errors.Is(kerr, procwalk.ErrGone) && !errors.Is(kerr, procwalk.ErrIdentity) {
				return fmt.Errorf("end process %d: %w", e.pid, kerr)
			}
		}

		return nil
	}, func(e procEntry, self int) bool { return e.ppid == self })
}

// processGroupSweeper ends nothing beyond the group kill that the step does.
// processGroupSweep is the sweep of mode process-group: it ends nothing.
func processGroupSweep(context.Context) (sweepResult, error) {
	return sweepResult{Kills: nil, Failure: protocol.SweepFailureNone, Rounds: 0, Detail: ""}, nil
}

// procSysWalk gives a procSys to the walker.
type procSysWalk struct{ sys procSys }

func (w procSysWalk) StartTime(pid int) (uint64, error) {
	data, err := w.sys.proc().ReadFile(strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, fmt.Errorf("read the stat file of process %d: %w", pid, err)
	}

	e, err := parseSweepStat(pid, data)
	if err != nil {
		return 0, err
	}

	return e.start, nil
}

func (w procSysWalk) Open(pid int) (procwalk.Pidfd, error) {
	fd, err := w.sys.pidfdOpen(pid)
	if err != nil {
		return fd, fmt.Errorf("open a handle of process %d: %w", pid, err)
	}

	return fd, nil
}

// selectSweeper returns the sweeper of the launcher. It is the only caller of
// the constructors. A failed subreaper call on Linux gives errSubreaperRefused
// and a sweeper of mode subreaper, so that the first step is refused.
func selectSweeper(sys procSys, now func() time.Time) (sweeper, error) {
	if p, err := newPID1Sweeper(sys, now); err == nil {
		return p.asSweeper(), nil
	}

	sub := &subreaperSweeper{core: sweepCore{sys: sys, now: now, pause: sleepCtx, helper: nil, helperMode: ""}}

	err := sys.setChildSubreaper()

	switch {
	case err == nil:
		return sub.asSweeper(), nil
	case errors.Is(err, errNoSubreaper):
		return sweeper{mode: protocol.CleanupProcessGroup, sweep: processGroupSweep, setHelper: nil}, nil
	default:
		return sub.asSweeper(), fmt.Errorf("%w: %w", errSubreaperRefused, err)
	}
}

// sweepState is what the rounds of one sweep keep.
type sweepState struct {
	started  time.Time
	self     int
	previous []procEntry
	// stalled is the number of rounds after the first one that left the
	// processes of previous, and since the time of that first one.
	stalled int
	since   time.Time
}

// note keeps the processes that a round left at the time now.
func (st *sweepState) note(left []procEntry, now time.Time) {
	if sameEntries(st.previous, left) {
		st.stalled++

		return
	}

	st.previous, st.stalled, st.since = left, 0, now
}

// survived reports whether the same processes stayed for stallTime.
func (st *sweepState) survived(now time.Time) bool {
	return st.stalled > 0 && now.Sub(st.since) >= stallTime
}

// pause returns the wait before the next round.
func (st *sweepState) pause() time.Duration {
	d := roundPause
	for range st.stalled {
		d = min(d+d, maxRoundPause)
	}

	return d
}

// run is the loop of the sweep. kill is the first part of a round. mine tells
// whether a scanned process counts against the sweep.
func (c *sweepCore) run(
	ctx context.Context, kill func() error, mine func(e procEntry, self int) bool,
) (sweepResult, error) {
	res := sweepResult{Kills: nil, Failure: protocol.SweepFailureNone, Rounds: 0, Detail: ""}
	st := &sweepState{started: c.now(), self: c.sys.getpid(), previous: nil, stalled: 0, since: time.Time{}}

	for round := 1; ; round++ {
		if err := ctx.Err(); err != nil {
			return res, fmt.Errorf("the process sweep stopped: %w", err)
		}

		if err := c.checkCap(st, round, &res); err != nil {
			return res, err
		}

		res.Rounds = round

		done, err := c.round(ctx, st, kill, mine, &res)
		if err != nil || done {
			return res, err
		}

		c.pause(ctx, st.pause())
	}
}

// checkCap fails the sweep at its bound of rounds or time.
func (c *sweepCore) checkCap(st *sweepState, round int, res *sweepResult) error {
	if round > maxSweepRounds {
		res.Failure = protocol.SweepFailureCapRounds
		res.Detail = fmt.Sprintf("the process sweep stopped at its cap of %d rounds", maxSweepRounds)

		return errSweepCap
	}

	if c.now().Sub(st.started) >= maxSweepTime {
		res.Failure = protocol.SweepFailureCapTime
		res.Detail = fmt.Sprintf(
			"the process sweep stopped at its cap of %d seconds after %d rounds",
			int(maxSweepTime.Seconds()),
			res.Rounds,
		)

		return errSweepCap
	}

	return nil
}

// round runs one round: the visibility check, the kill, the reap and the new
// scan. It returns true when the scan is empty.
func (c *sweepCore) round(
	ctx context.Context, st *sweepState, kill func() error, mine func(procEntry, int) bool, res *sweepResult,
) (bool, error) {
	if err := c.checkVisible(st.self); err != nil {
		return false, failProc(res, err)
	}

	// Another failed kill does not end the sweep: the new scan decides. With a
	// separate step user, the kill of the launcher gets EPERM in each round, and
	// the helper ends the processes.
	if err := kill(); errors.Is(err, errNotPID1) {
		return false, err
	}

	if err := c.helperPart(ctx, st, res); err != nil {
		return false, err
	}

	reaped, err := c.reapAll()
	res.Kills = append(res.Kills, reaped...)

	if err != nil {
		return false, failProc(res, err)
	}

	left, err := c.countLeft(st.self, mine)
	if err != nil {
		return false, failProc(res, err)
	}

	if len(left) == 0 {
		return true, nil
	}

	// Scans that list the same processes for stallTime prove that the launcher
	// cannot end them, for example those of another user or the zombie of
	// another parent. More rounds would not help.
	now := c.now()
	st.note(left, now)

	if st.survived(now) {
		res.Failure = protocol.SweepFailureSurvivor
		res.Detail = fmt.Sprintf("the process sweep left %d processes", len(left))

		return false, errSweepSurvivor
	}

	return false, nil
}

// helperPart is part (b) of a round: with a separate step user, run the sweep
// helper, check that the scan sees it, and reap it. A failed helper fails the
// sweep with the reason helper, and no next round runs.
func (c *sweepCore) helperPart(ctx context.Context, st *sweepState, res *sweepResult) error {
	if c.helper == nil {
		return nil
	}

	h, err := c.runHelper(ctx, c.helperMode, st)
	if err == nil && h != nil {
		err = c.checkHelperVisible(st.self, h)
	}

	if rerr := c.reapHelper(h); rerr != nil && err == nil {
		err = rerr
	}

	if err == nil {
		return nil
	}

	if errors.Is(err, errProcView) || errors.Is(err, errSweepProc) {
		return failProc(res, err)
	}

	res.Failure = protocol.SweepFailureHelper
	res.Detail = "the sweep helper did not end the processes of the step user: " + err.Error()

	return err
}

// reapHelper reaps the helper that ended, so that the next scan does not count
// it and the reap of the orphans does not record it as a kill. A nil helper has
// nothing to reap.
func (c *sweepCore) reapHelper(h *helperProc) error {
	if h == nil {
		return nil
	}

	if err := c.sys.reap(h.PID); err != nil {
		return fmt.Errorf("%w: reap: %w", errSweepHelper, err)
	}

	if h.Done == nil {
		return nil
	}

	if err := h.Done(); err != nil {
		return fmt.Errorf("%w: %w", errSweepHelper, err)
	}

	return nil
}

// checkHelperVisible proves that the scan lists the helper as a child of the
// launcher with the start time that the launcher read after the start. A /proc
// that hides the processes of the step user would not list it.
func (c *sweepCore) checkHelperVisible(self int, h *helperProc) error {
	entries, err := c.scan()
	if err != nil {
		return fmt.Errorf("%w: %w", errSweepProc, err)
	}

	for _, e := range entries {
		if e.pid == h.PID {
			if e.start != h.Start || e.ppid != self {
				return fmt.Errorf("%w: the scan lists process %d with another start time or parent", errProcView, h.PID)
			}

			return nil
		}
	}

	return fmt.Errorf("%w: the scan does not list the sweep helper, process %d", errProcView, h.PID)
}

// failProc records the failure of a scan that cannot see.
func failProc(res *sweepResult, err error) error {
	res.Failure = protocol.SweepFailureProc
	res.Detail = err.Error()

	return fmt.Errorf("%w: %w", errSweepProc, err)
}

// sameEntries reports whether two scans list the same processes.
func sameEntries(a, b []procEntry) bool {
	if len(a) != len(b) {
		return false
	}

	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}

	return true
}

// checkVisible proves that the scan can see every process of the namespace.
func (c *sweepCore) checkVisible(self int) error {
	files := c.sys.proc()

	link, err := files.Readlink("self")
	if err != nil {
		return fmt.Errorf("read /proc/self: %w", err)
	}

	if link != strconv.Itoa(self) {
		return fmt.Errorf("%w: /proc/self is process %s, not process %d", errProcView, link, self)
	}

	data, err := files.ReadFile("self/mountinfo")
	if err != nil {
		return fmt.Errorf("read /proc/self/mountinfo: %w", err)
	}

	return checkProcMount(string(data))
}

// checkProcMount checks that mountinfo shows a proc mount at /proc that hides
// no process.
func checkProcMount(mountinfo string) error {
	found := false

	for line := range strings.SplitSeq(mountinfo, "\n") {
		opts, ok := procMountOptions(strings.Fields(line))
		if !ok {
			continue
		}

		found = true

		for _, o := range opts {
			if err := checkProcOption(o); err != nil {
				return err
			}
		}
	}

	if !found {
		return fmt.Errorf("%w: no proc mount at /proc", errProcView)
	}

	return nil
}

// procMountOptions returns the mount options and the super options of a
// mountinfo line that is the proc mount at /proc.
func procMountOptions(fields []string) ([]string, bool) {
	if len(fields) < 7 || fields[4] != "/proc" {
		return nil, false
	}

	sep := indexOf(fields, "-")
	if sep < 0 || len(fields) < sep+4 || fields[sep+1] != "proc" {
		return nil, false
	}

	return strings.Split(fields[5]+","+fields[sep+3], ","), true
}

// checkProcOption refuses a mount option that hides a process.
func checkProcOption(o string) error {
	if v, ok := strings.CutPrefix(o, "hidepid="); ok && v != "0" && v != "off" {
		return fmt.Errorf("%w: the proc mount has %s", errProcView, o)
	}

	if o == "subset=pid" {
		return fmt.Errorf("%w: the proc mount has subset=pid", errProcView)
	}

	return nil
}

func indexOf(fields []string, want string) int {
	for i, f := range fields {
		if f == want {
			return i
		}
	}

	return -1
}

// scan lists the processes of /proc. An entry whose name is not a decimal
// number above 0 is no process. A process that ends during the scan is gone.
// Any other read error means that the scan cannot see.
func (c *sweepCore) scan() ([]procEntry, error) {
	files := c.sys.proc()

	names, err := files.ReadDir(".")
	if err != nil {
		return nil, fmt.Errorf("read /proc: %w", err)
	}

	var out []procEntry

	for _, name := range names {
		pid, ok := procPID(name)
		if !ok {
			continue
		}

		data, err := files.ReadFile(name + "/stat")
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
				continue
			}

			return nil, fmt.Errorf("read the stat file of process %d: %w", pid, err)
		}

		e, err := parseSweepStat(pid, data)
		if err != nil {
			return nil, err
		}

		out = append(out, e)
	}

	return out, nil
}

// procPID returns the process ID of a /proc entry name: a decimal number
// above 0 that fits an int. "self", "0", "-1" and "abc" are no process.
func procPID(name string) (int, bool) {
	for _, r := range name {
		if r < '0' || r > '9' {
			return 0, false
		}
	}

	pid, err := strconv.Atoi(name)
	if err != nil || pid <= 0 {
		return 0, false
	}

	return pid, true
}

// parseSweepStat reads the state, the parent and the start time from a stat file.
// The comm field can hold spaces and parentheses, so the parse starts after
// the last ')'.
func parseSweepStat(pid int, data []byte) (procEntry, error) {
	s := string(data)

	_, tail, found := strings.CutLast(s, ")")
	if !found {
		return procEntry{}, fmt.Errorf("%w: process %d has no comm", errProcStat, pid)
	}

	// Field 3 is the state; field 4 the parent; field 22 the start time.
	rest := strings.Fields(tail)
	if len(rest) <= statStartField {
		return procEntry{}, fmt.Errorf("%w: process %d has a short file", errProcStat, pid)
	}

	ppid, err := strconv.Atoi(rest[1])
	if err != nil {
		return procEntry{}, fmt.Errorf("%w: the parent of process %d is not a number", errProcStat, pid)
	}

	start, err := strconv.ParseUint(rest[statStartField], 10, 64)
	if err != nil {
		return procEntry{}, fmt.Errorf("%w: the start time of process %d is not a number", errProcStat, pid)
	}

	return procEntry{pid: pid, ppid: ppid, start: start, zombie: rest[0] == "Z"}, nil
}

// countLeft scans and returns the processes that count against the sweep.
// A zombie of another parent counts. A zombie child that the launcher reaped
// is gone from /proc, so it does not count.
func (c *sweepCore) countLeft(self int, mine func(procEntry, int) bool) ([]procEntry, error) {
	entries, err := c.scan()
	if err != nil {
		return nil, err
	}

	var left []procEntry

	for _, e := range entries {
		if mine(e, self) {
			left = append(left, e)
		}
	}

	return left, nil
}

// reapAll reaps each zombie child of the launcher with a record. A zombie
// child is a process of /proc with the state Z and the launcher as its
// parent. The launcher reads comm before the reap, because the reap removes
// /proc/<pid>. It reaps only when no step command, no helper and no
// dustpan-step-child runs, so it never takes a status that an exec.Cmd
// waits for.
func (c *sweepCore) reapAll() ([]SweepKill, error) {
	entries, err := c.scan()
	if err != nil {
		return nil, err
	}

	self := c.sys.getpid()

	var kills []SweepKill

	for _, e := range entries {
		if !e.zombie || e.ppid != self {
			continue
		}

		comm := c.readComm(e.pid)

		if err := c.sys.reap(e.pid); errors.Is(err, errNotReaped) {
			// A record is for a process that the launcher collected. Another
			// round collects this one and records it once.
			continue
		} else if err != nil {
			return kills, fmt.Errorf("reap process %d: %w", e.pid, err)
		}

		kills = append(kills, SweepKill{PID: e.pid, Comm: comm})
	}

	return kills, nil
}

// readComm reads the comm name of a zombie. A name that the launcher cannot
// read gives an empty comm; the record still names the process.
func (c *sweepCore) readComm(pid int) string {
	data, err := c.sys.proc().ReadFile(strconv.Itoa(pid) + "/comm")
	if err != nil {
		return ""
	}

	return escapeComm(string(data))
}

// escapeComm cuts comm to maxComm bytes and escapes each control character
// and each byte that is not printable ASCII, so that a step cannot forge a
// line of a log.
func escapeComm(comm string) string {
	comm = strings.TrimSuffix(comm, "\n")
	if len(comm) > maxComm {
		comm = comm[:maxComm]
	}

	var b strings.Builder

	for i := range len(comm) {
		ch := comm[i]
		if ch >= 0x20 && ch < 0x7f && ch != '\\' {
			b.WriteByte(ch)

			continue
		}

		fmt.Fprintf(&b, "\\x%02x", ch)
	}

	return b.String()
}
