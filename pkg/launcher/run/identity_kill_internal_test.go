//go:build linux

package run

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// idBUID and idBGID are the step user of the tests in this file.
const (
	idBUID = 3000
	idBGID = 3000
)

// idBMode is what the fake step child does for one operation.
type idBMode int

const (
	// idBPass ends with exit code 0. The real child gives exit code 0 also
	// for ESRCH, so this mode is the ESRCH answer too.
	idBPass idBMode = iota
	// idBEPERM ends with exit code 1 and the text of EPERM.
	idBEPERM
	// idBOther ends with exit code 1 and the text of another error.
	idBOther
	// idBHang does not end before the launcher stops its wait.
	idBHang
	// idBPathErr ends with exit code 1 and an error text with the path of the
	// directory that it works on, like the error of a failed system call.
	idBPathErr
	// idBKillGroup ends the process group of the call with the signal KILL,
	// as the real child does, and ends with exit code 0.
	idBKillGroup
	// idBCtlErr ends with exit code 1 and an error text with CR, LF and
	// another control character, in two lines.
	idBCtlErr
)

// idBShell returns the shell commands of the fake child for mode m.
func idBShell(m idBMode) string {
	switch m {
	case idBPass:
		return ":"
	case idBEPERM:
		return `echo "operation not permitted" >&2; exit 1`
	case idBOther:
		return `echo "invalid argument" >&2; exit 1`
	case idBHang:
		return `echo "hang $$" >> "$rec"; exec /bin/sleep 30`
	case idBPathErr:
		return `echo "cannot remove $2/$3" >&2; exit 1`
	case idBKillGroup:
		return `/bin/kill -s KILL -- "-$2"`
	case idBCtlErr:
		return `printf 'bad\r\nline\001end\n' >&2; exit 1`
	}

	return "exit 1"
}

// idBScript returns the fake child. It writes one line to rec for each
// operation. For group, the line holds the stat line of the process group
// leader, or gone when the process was reaped.
func idBScript(rec string, remove, intr, kill idBMode) string {
	removeBody := idBShell(remove)
	if remove == idBPass {
		removeBody = `/bin/rm -rf -- "$2/$3"`
	}

	return fmt.Sprintf(`#!/bin/sh
rec='%s'
case "$1" in
probe) exit 0;;
mkdir) /bin/mkdir -m 700 -- "$2/$3" || exit 1; echo "mkdir $3" >> "$rec";;
remove) echo "remove $3" >> "$rec"; %s;;
group) s=$(/bin/cat "/proc/$2/stat" 2>/dev/null) || s=gone
  echo "group $2 $3 $s" >> "$rec"
  case "$3" in
  INT) %s;;
  KILL) %s;;
  esac;;
*) exit 1;;
esac
exit 0
`, rec, removeBody, idBShell(intr), idBShell(kill))
}

// idBChild is a fake step child: a shell script and the file of its calls.
type idBChild struct {
	exe string
	rec string
}

// idBNewChild writes a fake step child that the step user can run. It stops
// each child that does not end at the end of the test.
func idBNewChild(t *testing.T, remove, intr, kill idBMode) idBChild {
	t.Helper()

	base := t.TempDir()

	// The step user searches the temporary directory and its parent.
	for _, dir := range []string{base, filepath.Dir(base)} {
		if err := syscall.Chmod(dir, 0o711); err != nil {
			t.Fatalf("chmod: %v", err)
		}
	}

	c := idBChild{exe: filepath.Join(base, "child"), rec: filepath.Join(base, "calls")}
	if strings.ContainsRune(c.rec, '\'') {
		t.Fatalf("the path %q has a quote", c.rec)
	}

	if err := os.WriteFile(c.rec, nil, 0o600); err != nil {
		t.Fatalf("write the call file: %v", err)
	}

	// The step user appends to the call file of the launcher user.
	if err := syscall.Chmod(c.rec, 0o666); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	if err := os.WriteFile(c.exe, []byte(idBScript(c.rec, remove, intr, kill)), 0o600); err != nil {
		t.Fatalf("write the child: %v", err)
	}

	if err := syscall.Chmod(c.exe, 0o755); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	t.Cleanup(func() { c.stopHung(t) })
	c.probe(t)

	return c
}

// probe runs the child once as the launcher user until no forked process
// holds the write descriptor of the new file (ETXTBSY).
func (c idBChild) probe(t *testing.T) {
	t.Helper()

	id := stepIdentity{user: nil, self: testOwner(t), exe: c.exe}

	for range 100 {
		err := id.runChild([]string{"probe"}, nil, io.Discard)
		if err == nil {
			return
		}

		if !errors.Is(err, syscall.ETXTBSY) {
			t.Fatalf("probe the child: %v", err)
		}

		timer := time.NewTimer(10 * time.Millisecond)

		select {
		case <-timer.C:
		case <-t.Context().Done():
			timer.Stop()
			t.Fatalf("probe the child: %v", t.Context().Err())
		}
	}

	t.Fatal("the child stays busy")
}

// lines returns the calls of the child.
func (c idBChild) lines(t *testing.T) []string {
	t.Helper()

	data, err := os.ReadFile(c.rec)
	if err != nil {
		t.Fatalf("read the calls of the child: %v", err)
	}

	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// stopHung kills each child that did not end.
func (c idBChild) stopHung(t *testing.T) {
	t.Helper()

	for _, line := range c.lines(t) {
		rest, ok := strings.CutPrefix(line, "hang ")
		if !ok {
			continue
		}

		pid, err := strconv.Atoi(rest)
		if err != nil {
			t.Errorf("the pid of a child: %v", err)

			continue
		}

		if err = syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			t.Errorf("kill the child %d: %v", pid, err)
		}
	}
}

// idBRec records the waits for the end and the signals of the launcher, in
// order.
type idBRec struct {
	mu    sync.Mutex
	lines []string
	// killErr is the answer of each signal of the launcher. The test sets it
	// before the run.
	killErr error
}

func (k *idBRec) add(line string) {
	k.mu.Lock()
	defer k.mu.Unlock()

	k.lines = append(k.lines, line)
}

func (k *idBRec) list() []string {
	k.mu.Lock()
	defer k.mu.Unlock()

	return slices.Clone(k.lines)
}

// kill records a signal of the launcher with the state of the process, sends
// no signal, and returns killErr.
func (k *idBRec) kill(target int, sig syscall.Signal) error {
	pid := target
	if target < 0 {
		pid = -target
	}

	stat := "gone"
	if data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil {
		stat = strings.TrimSpace(string(data))
	}

	what := "process"
	if target < 0 {
		what = "group"
	}

	k.add(fmt.Sprintf("%s %d %s %s", what, pid, idBSigName(sig), stat))

	return k.killErr
}

// idBSigName returns the name of sig in the grammar of the child.
func idBSigName(sig syscall.Signal) string {
	if sig == syscall.SIGINT {
		return "INT"
	}

	if sig == syscall.SIGKILL {
		return "KILL"
	}

	return sig.String()
}

// idBSys is the system of the launcher with a record of each wait for the
// end of a step.
type idBSys struct {
	procSys

	rec *idBRec
}

func (s idBSys) waitEnd(pid int) error {
	err := s.procSys.waitEnd(pid)
	s.rec.add("waitEnd")

	return err
}

// idBLog keeps each log record.
type idBLog struct {
	mu   sync.Mutex
	recs []slog.Record
}

func (h *idBLog) Enabled(context.Context, slog.Level) bool { return true }

func (h *idBLog) Handle(_ context.Context, rec slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.recs = append(h.recs, rec.Clone())

	return nil
}

func (h *idBLog) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *idBLog) WithGroup(string) slog.Handler { return h }

// signalErr returns the error of the record of a step that failed closed
// after a signal, or nil.
func (h *idBLog) signalErr() error {
	h.mu.Lock()
	defer h.mu.Unlock()

	for i := range h.recs {
		rec := &h.recs[i]
		if rec.Level != slog.LevelError || rec.Message != "signal a step" {
			continue
		}

		var found error

		rec.Attrs(func(a slog.Attr) bool {
			if err, ok := a.Value.Any().(error); ok && a.Key == "error" {
				found = err

				return false
			}

			return true
		})

		if found != nil {
			return found
		}
	}

	return nil
}

// idBNeedRoot skips a test that starts a child as another user.
func idBNeedRoot(t *testing.T) {
	t.Helper()

	if os.Geteuid() != 0 {
		t.Skip("the test starts a process as another user: it needs user 0")
	}
}

// idBStepUser returns the step user of the tests in this file.
func idBStepUser() *launcher.StepUser {
	return &launcher.StepUser{UID: idBUID, GID: idBGID}
}

// idBCase is one row at one kill site: the run, its fake child, the record
// of the launcher and its log.
type idBCase struct {
	site  idBSite
	user  bool
	child idBChild
	rec   *idBRec
	h     *idBLog
	r     *phaseRun
}

// idBNewCase returns a row at site with the step user u, or none, and a fake
// child that answers INT with intr and KILL with kill.
func idBNewCase(t *testing.T, site idBSite, u *launcher.StepUser, intr, kill idBMode) *idBCase {
	t.Helper()

	if u != nil {
		idBNeedRoot(t)
	}

	c := &idBCase{
		site: site, user: u != nil, child: idBNewChild(t, idBPass, intr, kill), rec: new(idBRec), h: new(idBLog),
		r: guardRun(t, newGuardTransport(), assignmentOf("", "")),
	}

	c.r.identity = stepIdentity{user: u, self: testOwner(t), exe: c.child.exe}
	c.r.kill = c.rec.kill
	c.r.sys = idBSys{procSys: c.r.sys, rec: c.rec}
	c.r.log = slog.New(c.h)
	c.r.cfg.Grace = func(bool) time.Duration { return time.Hour }

	return c
}

// idBSiteKind is a kill site of a step.
type idBSiteKind int

const (
	idBEnd idBSiteKind = iota
	idBTimeout
	idBCancel
	idBStop
	idBGrace
	idBContext
	idBLost
	idBCheck
)

// idBSite is one kill site, the signal of the site and the group calls that
// the site gives, as "<signal> <state>". The state is run for a process that
// still runs, Z for a process that ended and is not reaped, and gone for a
// reaped process.
type idBSite struct {
	name  string
	kind  idBSiteKind
	sig   string
	calls []string
}

// idBSites returns each kill site.
func idBSites() []idBSite {
	running := []string{"KILL run", "KILL Z"}
	interrupt := []string{"INT run", "KILL Z"}

	return []idBSite{
		{name: "the end of a step", kind: idBEnd, sig: "KILL", calls: []string{"KILL Z"}},
		{name: "the timeout", kind: idBTimeout, sig: "INT", calls: interrupt},
		{name: "a cancel", kind: idBCancel, sig: "INT", calls: interrupt},
		{name: "a stop signal", kind: idBStop, sig: "INT", calls: interrupt},
		{name: "the grace kill", kind: idBGrace, sig: "KILL", calls: []string{"INT run", "KILL run", "KILL Z"}},
		{name: "the end of the context", kind: idBContext, sig: "KILL", calls: running},
		{name: "a lost claim", kind: idBLost, sig: "KILL", calls: running},
		{name: "a refusal of checkStarted", kind: idBCheck, sig: "KILL", calls: []string{"KILL run"}},
	}
}

// idBArm sets the cause of the site on the run and the step, and returns the
// context of the step.
func idBArm(t *testing.T, r *phaseRun, site idBSite, step *protocol.Step) context.Context {
	t.Helper()

	ctx := t.Context()

	switch site.kind {
	case idBTimeout:
		step.Timeout = protocol.FromStd(time.Millisecond)
	case idBGrace:
		step.Timeout = protocol.FromStd(time.Millisecond)
		r.cfg.Grace = func(bool) time.Duration { return time.Millisecond }
	case idBCancel:
		r.set(func() { r.canceled = true })
	case idBStop:
		stop := make(chan struct{})
		close(stop)
		r.cfg.Stop = stop
	case idBContext:
		ended, cancel := context.WithCancel(ctx)
		cancel()

		ctx = ended
	case idBLost:
		r.markLost()
	case idBEnd, idBCheck:
		// The step ends by itself, or failStarted gets it.
	default:
		t.Fatalf("unknown kill site %d", site.kind)
	}

	return ctx
}

// idBDrive starts a step process and runs the site on it: endStep, or
// failStarted for the site of checkStarted. The process of a running site
// runs for 2 seconds, and the fake signals do not end it.
func idBDrive(t *testing.T, c *idBCase) (stepResult, *exec.Cmd) {
	t.Helper()

	r, site := c.r, c.site

	cmd := exec.CommandContext(t.Context(), "sleep", "2")
	if site.kind == idBEnd {
		cmd = exec.CommandContext(t.Context(), "true")
	}

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}

	cmd.Stdout, cmd.Stderr, cmd.SysProcAttr = pw, pw, sysProcAttr()

	if err = cmd.Start(); err != nil {
		t.Fatalf("start the step process: %v", err)
	}

	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			stopTestProcess(t, cmd)
		}
	})

	step := stepOf()
	ctx := idBArm(t, r, site, &step)
	log := launcher.NewMasker(func([]byte) error { return nil })

	if site.kind == idBCheck {
		st := &startedStep{step: &step, cmd: cmd, log: log, pr: pr, pw: pw}

		return r.failStarted(ctx, st, ErrStepCredential), cmd
	}

	r.closeFile(pw)

	return r.endStep(ctx, &startedStep{step: &step, cmd: cmd, log: log, pr: pr, pw: pw}, func() error {
		return pump(pr, log)
	}), cmd
}

// idBGroupCalls returns the group calls of lines as "group <pgid> <signal>
// <state>".
func idBGroupCalls(lines []string) []string {
	var calls []string

	for _, line := range lines {
		f := strings.SplitN(line, " ", 4)
		if len(f) != 4 || f[0] != "group" {
			continue
		}

		calls = append(calls, strings.Join([]string{f[0], f[1], f[2], idBStateOf(f[3])}, " "))
	}

	return calls
}

// idBStateOf returns run, Z or gone for a stat line, or gone.
func idBStateOf(stat string) string {
	i := strings.LastIndexByte(stat, ')')

	switch {
	case stat == "gone":
		return "gone"
	case i < 0 || i+2 >= len(stat):
		return "unknown"
	case stat[i+2] == 'Z':
		return "Z"
	default:
		return "run"
	}
}

// idBWantCalls checks the group calls of the site: from the child with a
// step user, from the launcher with none, and none from the other path.
func idBWantCalls(t *testing.T, c *idBCase, pid int) {
	t.Helper()

	launcherCalls := idBGroupCalls(c.rec.list())
	childCalls := idBGroupCalls(c.child.lines(t))

	got, other, path := childCalls, launcherCalls, "the launcher"
	if !c.user {
		got, other, path = launcherCalls, childCalls, "the child"
	}

	if len(other) != 0 {
		t.Errorf("signals from %s = %q, want none", path, other)
	}

	// The launcher sends SIGKILL again until the process ends, so the number of
	// these calls depends on the time of the end.
	got = slices.Compact(got)

	// The launcher sends SIGKILL again until the process ends, so the number of
	// these calls depends on the time of the end.
	got = slices.Compact(got)

	want := make([]string, 0, len(c.site.calls))
	for _, call := range c.site.calls {
		want = append(want, fmt.Sprintf("group %d %s", pid, call))
	}

	if !slices.Equal(got, want) {
		t.Errorf("group calls = %q, want %q", got, want)
	}
}

// idBRefusals returns the refusal records of the run.
func idBRefusals(t *testing.T, r *phaseRun) []string {
	t.Helper()

	audit, ok := r.audit.(*guardAudit)
	if !ok {
		t.Fatalf("audit type = %T, want *guardAudit", r.audit)
	}

	audit.mu.Lock()
	defer audit.mu.Unlock()

	return slices.Clone(audit.calls)
}

// idBSignalMode is one answer of the child at a kill site.
type idBSignalMode struct {
	name string
	mode idBMode
	user bool
	// text is in the error of a failed signal; empty for a signal that passes.
	text string
}

// TestSignalGroupFailsClosed sends each failure of the group signal to each
// kill site: a child that returns EPERM, a child that returns another error and
// a child that does not end. Each fails the step closed with ErrStepSignal, the
// reason "<signalFailedReason>: <detail>." and a refusal record, and keeps the
// sandbox failure for ExitSandbox. ESRCH (exit code 0 of the child) passes.
// With no step user, no child starts and the launcher signals the group
// itself; a failed signal of the launcher gives signalFailedReason alone and
// no sandbox failure. The site of checkStarted always keeps the sandbox
// failure.
//
// Removal test: make killGroup log the error of the child and return nil, and
// the EPERM rows pass the step.
func TestSignalGroupFailsClosed(t *testing.T) {
	t.Parallel()

	modes := []idBSignalMode{
		{name: "EPERM", mode: idBEPERM, user: true, text: "operation not permitted"},
		{name: "another error", mode: idBOther, user: true, text: "invalid argument"},
		{name: "a child that does not end", mode: idBHang, user: true, text: "did not end"},
		{name: "ESRCH", mode: idBPass, user: true, text: ""},
		{name: "no step user", mode: idBPass, user: false, text: ""},
		{name: "no step user and EPERM", mode: idBEPERM, user: false, text: "operation not permitted"},
	}

	for _, site := range idBSites() {
		// The interrupt has one row: the timeout.
		if site.kind == idBCancel || site.kind == idBStop {
			continue
		}

		for _, m := range modes {
			t.Run(site.name+": "+m.name, func(t *testing.T) {
				t.Parallel()

				idBSignalRow(t, site, m)
			})
		}
	}
}

// idBSignalRow runs one row of TestSignalGroupFailsClosed.
func idBSignalRow(t *testing.T, site idBSite, m idBSignalMode) {
	t.Helper()

	var u *launcher.StepUser
	if m.user {
		u = idBStepUser()
	}

	intr, kill := idBPass, m.mode
	if site.sig == "INT" {
		intr, kill = m.mode, idBPass
	}

	c := idBNewCase(t, site, u, intr, kill)
	if !m.user && m.mode != idBPass {
		c.rec.killErr = syscall.EPERM
	}

	res, cmd := idBDrive(t, c)

	idBWantCalls(t, c, cmd.Process.Pid)

	// A failed signal of the child, and a refusal of checkStarted, keep the
	// sandbox failure. A failed signal of the launcher itself does not.
	wantSandbox := site.kind == idBCheck || (m.user && m.text != "")
	if c.r.sandboxFailed() != wantSandbox {
		t.Errorf("sandbox failure kept = %t, want %t (ExitSandbox)", c.r.sandboxFailed(), wantSandbox)
	}

	if m.text == "" {
		refusals := idBRefusals(t, c.r)
		if res.reason == signalFailedReason || len(refusals) != 0 || c.h.signalErr() != nil {
			t.Fatalf("result = %+v, refusals = %q, signal error = %v; want no failed signal",
				res, refusals, c.h.signalErr())
		}

		return
	}

	idBWantSignalFailed(t, c, res, m)
}

// idBWantSignalFailed checks a step that failed closed after a failed signal
// whose error holds the text of m. With a step user, the reason is
// signalFailedReason, ": ", the detail of the child and a period, and the
// error wraps ErrStepSignal. With no step user, the reason is
// signalFailedReason alone.
func idBWantSignalFailed(t *testing.T, c *idBCase, res stepResult, m idBSignalMode) {
	t.Helper()

	if res.exitCode != -1 {
		t.Fatalf("result = %+v, want exit code -1", res)
	}

	if m.user {
		if !strings.HasPrefix(res.reason, signalFailedReason+": ") || !strings.HasSuffix(res.reason, ".") ||
			!strings.Contains(res.reason, m.text) {
			t.Fatalf("reason = %q, want %q, the detail with %q and a period",
				res.reason, signalFailedReason+": ", m.text)
		}
	} else if res.reason != signalFailedReason {
		t.Fatalf("reason = %q, want %q", res.reason, signalFailedReason)
	}

	err := c.h.signalErr()
	if err == nil || errors.Is(err, ErrStepSignal) != m.user || !strings.Contains(err.Error(), m.text) {
		t.Fatalf("signal error = %v, want %q, and ErrStepSignal = %t", err, m.text, m.user)
	}

	refusals := idBRefusals(t, c.r)
	if len(refusals) != 1 || !strings.HasSuffix(refusals[0], " step "+res.reason) {
		t.Fatalf("refusals = %q, want one with the reason %q", refusals, res.reason)
	}
}

// TestKillBeforeReap checks the order at each kill site, with a step user and
// with none. At a site where the step runs, the group kill comes first: the
// process still runs, no wait for its end came before, and it is not reaped.
// At the end of a step, the launcher waits for the end (waitEnd, which does not
// reap), kills the group of the zombie, and then reaps. With a step user, the
// child does the group kill, and the reap comes after the end of the child.
//
// Removal test: reap before the group kill in endStep, and the group kill
// finds the process gone.
func TestKillBeforeReap(t *testing.T) {
	t.Parallel()

	for _, site := range idBSites() {
		for _, u := range []*launcher.StepUser{idBStepUser(), nil} {
			name := site.name + ": no step user"
			if u != nil {
				name = site.name + ": a step user"
			}

			t.Run(name, func(t *testing.T) {
				t.Parallel()

				c := idBNewCase(t, site, u, idBPass, idBPass)

				res, cmd := idBDrive(t, c)
				if res.reason == signalFailedReason {
					t.Fatalf("result = %+v, want no failed signal", res)
				}

				idBWantCalls(t, c, cmd.Process.Pid)
				idBWantOrder(t, c, cmd)
			})
		}
	}
}

// idBWantOrder checks the reap at the end, and the order of the wait for the
// end and the first group kill of the launcher.
func idBWantOrder(t *testing.T, c *idBCase, cmd *exec.Cmd) {
	t.Helper()

	if cmd.ProcessState == nil {
		t.Error("the step process is not reaped after the group kill")
	}

	site, user := c.site, c.user
	lines := c.rec.list()
	wait := slices.Index(lines, "waitEnd")
	first := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "group ") })

	switch {
	case site.kind == idBCheck:
		if wait >= 0 {
			t.Errorf("calls = %q, want no wait for the end at the kill of checkStarted", lines)
		}
	case wait < 0:
		t.Errorf("calls = %q, want a wait for the end with waitEnd", lines)
	case user:
		// The child holds the group calls: their states show the order.
	case site.kind == idBEnd && first < wait:
		t.Errorf("calls = %q, want the wait for the end before the group kill", lines)
	case site.kind != idBEnd && first > wait:
		t.Errorf("calls = %q, want the group kill before the wait for the end", lines)
	default:
		// The order is correct.
	}
}

// idBStepRoot returns a step root with mode 1733 that the step user reaches.
func idBStepRoot(t *testing.T) *os.Root {
	t.Helper()

	base := t.TempDir()
	for _, dir := range []string{base, filepath.Dir(base)} {
		if err := syscall.Chmod(dir, 0o711); err != nil {
			t.Fatalf("chmod: %v", err)
		}
	}

	path := filepath.Join(base, "steps")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := syscall.Chmod(path, syscall.S_ISVTX|0o733); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	root, err := os.OpenRoot(path)
	if err != nil {
		t.Fatalf("open the step root: %v", err)
	}

	t.Cleanup(func() { closeRoot(root) })

	return root
}

// idBDone returns the stored state of a step that ended with exit code and
// reason and was reported, so that the step loop starts no process for it.
func idBDone(name string, code int, reason string) StepState {
	return StepState{
		Name: name, State: stepDone, ExitCode: code, Reason: reason, StartedAt: "", FinishedAt: "",
		NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: 0, PidStart: "", BootID: "",
		Sid: 0, Reported: true, CleanupMode: "", SweepFailure: "",
	}
}

// idBRemoveReason starts the reason of a step after a failed removal of the
// directory of the previous step.
const idBRemoveReason = "the directory of the previous step could not be removed: "

// errIDBNoStart is the answer of the start seam in the removal rows: the
// test starts no step process.
var errIDBNoStart = errors.New("the test starts no step process")

// TestStepDirRemovalFailsClosed runs the step loop with a separate step user
// and a fake child. The first step is stored as reported, and the second step
// is fresh. A child that fails remove, and a child that does not end, start no
// next step: the directory of the next step is not made and no process starts.
// The next step gets a begin and an end with exit code -1, and the removal
// reason in its refusal record and its step log. The phase fails, and the
// sandbox failure is kept for ExitSandbox. This is the same after a first step
// that failed. A child that removes the directory lets the next step run.
//
// Removal test: ignore the error of endStepDir in runSteps, and the failure
// rows fail.
func TestStepDirRemovalFailsClosed(t *testing.T) {
	t.Parallel()

	tests := []idBRemoval{
		{"a child that fails remove", idBEPERM, false, "operation not permitted", false, false},
		{"a child that does not end", idBHang, false, "did not end", false, false},
		{"a failed first step and a child that fails remove", idBEPERM, true, "operation not permitted", false, false},
		{"an error with the path of the step root", idBPathErr, false, "cannot remove the step root/s-0", true, false},
		{"an error with CR, LF and a control character", idBCtlErr, false, "bad??line?end", false, true},
		{"a child that removes the directory", idBPass, false, "", false, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			idBNeedRoot(t)
			idBRemovalRow(t, tt)
		})
	}
}

// idBRemoval is one row of TestStepDirRemovalFailsClosed: the remove mode of
// the child, whether the first step failed, and the text of the removal
// error, empty for a removal that passes.
type idBRemoval struct {
	name       string
	remove     idBMode
	firstFails bool
	text       string
	// hidesRoot says that the error of the child holds the path of the step
	// root, and that no output of the launcher may hold it.
	hidesRoot bool
	// oneLine says that the error of the child has control characters, and that
	// no output of the launcher may hold one.
	oneLine bool
}

// idBRemovalRow runs the steps first and second with the remove mode of the
// child, and checks the start and the end of the second step.
func idBRemovalRow(t *testing.T, tt idBRemoval) {
	t.Helper()

	child := idBNewChild(t, tt.remove, idBPass, idBPass)

	first, second := stepOf(), stepOf()
	first.Name, second.Name = "first", "second"

	a := assignmentOf("", "")
	a.Steps = []protocol.Step{first, second}

	tr := newGuardTransport()
	r := guardRun(t, tr, a)
	r.identity = stepIdentity{user: idBStepUser(), self: testOwner(t), exe: child.exe}
	r.stepRootDir = idBStepRoot(t)

	root := r.stepRootDir.Name()
	if tt.hidesRoot {
		r.stepRoot = root
	}

	// The test starts no step process: each start is counted and refused.
	var starts atomic.Int32

	r.start = func(*exec.Cmd) error {
		starts.Add(1)

		return errIDBNoStart
	}

	idBStoreSteps(t, r, tt)

	fin := r.runSteps(t.Context())
	lines := child.lines(t)

	if !slices.Contains(lines, "mkdir s-0") || !slices.Contains(lines, "remove s-0") {
		t.Fatalf("calls = %q, want the directory of the first step made and removed", lines)
	}

	if starts.Load() != 0 {
		t.Fatalf("process starts = %d, want none", starts.Load())
	}

	loop := idBLoop{fin: fin, lines: lines, sandbox: r.sandboxFailed(), refusals: idBRefusals(t, r)}
	if tt.text == "" {
		if !fin.Succeeded || !slices.Contains(lines, "mkdir s-1") || loop.sandbox {
			t.Fatalf("finish = %+v, calls = %q; want the second step and no sandbox failure", fin, lines)
		}

		return
	}

	idBWantRemovalFailed(t, tt, loop, tr)
	idBWantHidden(t, tt, root, loop, tr)
}

// idBWantHidden runs the checks of a row that has a path of the step root or a
// control character in the error of the child.
func idBWantHidden(t *testing.T, tt idBRemoval, root string, loop idBLoop, tr *guardTransport) {
	t.Helper()

	if tt.hidesRoot {
		idBWantNoRoot(t, root, loop, tr)
	}

	if tt.oneLine {
		idBWantOneLine(t, loop, tr)
	}
}

// idBWantOneLine checks that no refusal record, no step log and no finish
// message holds a control character other than the one newline of a log line.
//
// Removal test: remove the oneLine calls of the launcher, and the CR and the
// LF of the child reach the refusal record and the log.
func idBWantOneLine(t *testing.T, got idBLoop, tr *guardTransport) {
	t.Helper()

	tr.mu.Lock()
	logged := string(slices.Concat(slices.Collect(idBChunks(tr.logs["second"]))...))
	tr.mu.Unlock()

	outputs := append([]string{got.fin.Message, strings.TrimSuffix(logged, "\n")}, got.refusals...)
	for _, out := range outputs {
		if strings.ContainsAny(out, "\r\n\x01") {
			t.Fatalf("output %q holds a control character of the child", out)
		}
	}
}

// idBWantNoRoot checks that the path of the step root is in no refusal record,
// no step log and no finish message of the phase, and that the refusal record
// names "the step root" in its place.
//
// Removal test: remove the strings.ReplaceAll of sandboxDetail, and the path
// is in the refusal record and in the log.
func idBWantNoRoot(t *testing.T, root string, got idBLoop, tr *guardTransport) {
	t.Helper()

	tr.mu.Lock()
	logged := string(slices.Concat(slices.Collect(idBChunks(tr.logs["second"]))...))
	tr.mu.Unlock()

	outputs := append([]string{got.fin.Message, logged}, got.refusals...)
	for _, out := range outputs {
		if strings.Contains(out, root) {
			t.Fatalf("output %q holds the path of the step root %q", out, root)
		}
	}

	if !strings.Contains(strings.Join(got.refusals, "\n"), "the step root") ||
		!strings.Contains(logged, "the step root") {
		t.Fatalf("refusals = %q, log = %q; want \"the step root\" in place of the path", got.refusals, logged)
	}
}

// idBStoreSteps stores the state of the first step as reported. The second
// step of the control row is stored too, so that it starts no process as the
// step user. In the other rows it is fresh.
func idBStoreSteps(t *testing.T, r *phaseRun, tt idBRemoval) {
	t.Helper()

	stored := []StepState{idBDone("first", 0, "")}
	if tt.firstFails {
		stored[0] = idBDone("first", -1, "the job was canceled")
	}

	if tt.text == "" {
		stored = append(stored, idBDone("second", 0, ""))
	}

	for i := range stored {
		if err := r.store.Store(stored[i].Name, stored[i]); err != nil {
			t.Fatalf("store the state of %s: %v", stored[i].Name, err)
		}
	}
}

// idBLoop is what the step loop did: its finish, the calls of the child,
// whether the sandbox failure is kept, and the refusal records.
type idBLoop struct {
	fin      protocol.Finish
	lines    []string
	sandbox  bool
	refusals []string
}

// idBWantRemovalFailed checks the phase after a failed removal of the first
// directory: no directory of the second step, a begin and an end of the
// second step with exit code -1 and the removal reason, a failed phase and the
// sandbox failure.
func idBWantRemovalFailed(t *testing.T, tt idBRemoval, got idBLoop, tr *guardTransport) {
	t.Helper()

	if slices.Contains(got.lines, "mkdir s-1") {
		t.Fatalf("calls = %q, want no directory of the second step", got.lines)
	}

	tr.mu.Lock()
	begins, ends := tr.begins, tr.ends
	end, ended := tr.endsOf["second"]
	logged := slices.Concat(slices.Collect(idBChunks(tr.logs["second"]))...)
	tr.mu.Unlock()

	if begins != 1 || ends != 1 || !ended || end.ExitCode != -1 {
		t.Fatalf("begins = %d, ends = %d, end of second = %+v (%t); want one begin and one end with exit code -1",
			begins, ends, end, ended)
	}

	idBWantRemovalReason(t, tt, got.refusals, logged)

	want := "step second: " + ErrStepDirRemove.Error()
	if got.fin.Succeeded || got.fin.Message != want {
		t.Fatalf("finish = %+v, want a failed phase with %q", got.fin, want)
	}

	if !got.sandbox {
		t.Fatal("the sandbox failure is not kept, want ExitSandbox")
	}
}

// idBWantRemovalReason checks the reason of the second step in its refusal
// record and in its step log: the removal reason, the detail with the text of
// the row, and a period.
func idBWantRemovalReason(t *testing.T, tt idBRemoval, refusals []string, logged []byte) {
	t.Helper()

	idx := slices.IndexFunc(refusals, func(c string) bool { return strings.Contains(c, " second "+idBRemoveReason) })
	if idx < 0 {
		t.Fatalf("refusals = %q, want one for second with %q", refusals, idBRemoveReason)
	}

	_, reason, _ := strings.Cut(refusals[idx], " second ")
	if !strings.HasSuffix(reason, ".") || !strings.Contains(reason, tt.text) {
		t.Fatalf("reason = %q, want the detail with %q and a period", reason, tt.text)
	}

	if !strings.Contains(string(logged), reason) {
		t.Fatalf("step log of second = %q, want the reason %q", logged, reason)
	}
}

// idBChunks yields the log chunks in their sequence order.
func idBChunks(chunks map[int][]byte) iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		for seq := range len(chunks) {
			if !yield(chunks[seq]) {
				return
			}
		}
	}
}
