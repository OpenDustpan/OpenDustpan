// Sweep helper (file helper.go): the sweep helper of the launcher. The launcher
// starts itself under the name dustpan-sweep-helper, as the step user, when a
// step runs as a separate step user. The launcher has no CAP_KILL, so it
// cannot end a process of the step user. The helper has the user ID of the
// step user and ends those processes.
//
// The helper has two argument lists: "pid1" and "subreaper". It has no group
// list: the group kill of a separate step user goes through the step child.
// The helper reads only /proc. It opens no socket, reads no variable and no
// secret, and writes only one line to its standard error when it refuses.

package procwalk

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strconv"
	"strings"
	"syscall"
)

// The two argument lists of the helper.
const (
	// HelperModePID1 ends every process that the step user may signal, with
	// kill(-1). The launcher is process 1.
	HelperModePID1 = "pid1"
	// HelperModeSubreaper ends each child of the launcher that the step user may
	// signal, through a pidfd.
	HelperModeSubreaper = "subreaper"
)

// Errors of the helper. Each one gives exit code 1 and one line on the
// standard error.
var (
	// ErrHelperArgs reports an argument list that is not on the allowlist.
	ErrHelperArgs = errors.New("the sweep helper takes pid1 or subreaper only")
	// ErrHelperEnvironment reports a start with an environment variable.
	ErrHelperEnvironment = errors.New("the sweep helper refuses an environment")
	// ErrHelperHarden reports a failed hardening call.
	ErrHelperHarden = errors.New("the sweep helper could not harden itself")
	// ErrHelperSession reports a start outside a session of its own.
	ErrHelperSession = errors.New("the sweep helper is not the leader of its session")
	// ErrHelperParent reports a parent that does not match the mode.
	ErrHelperParent = errors.New("the sweep helper refused: its parent does not match the mode")
	// ErrHelperParentChanged reports a parent that changed during the walk.
	ErrHelperParentChanged = errors.New("the sweep helper stopped: its parent changed")
	// ErrHelperProc reports a /proc that the helper cannot read or parse.
	ErrHelperProc = errors.New("the sweep helper cannot read /proc")
)

// HelperSystem holds the calls of the helper. The tests give a fake. Its calls are
// the only ways that the helper reads or signals.
type HelperSystem struct {
	// SetNoNewPrivs sets PR_SET_NO_NEW_PRIVS.
	SetNoNewPrivs func() error
	// SetNotDumpable sets PR_SET_DUMPABLE to 0.
	SetNotDumpable func() error
	// Getpid and Getppid return the process IDs of the helper.
	Getpid  func() int
	Getppid func() int
	// Getsid returns the session ID of the calling process.
	Getsid func() (int, error)
	// KillAll sends SIGKILL with kill(-1). Only mode pid1 calls it, behind
	// the check of the parent.
	KillAll func() error
	// ReadFile reads the file name below /proc.
	ReadFile func(name string) ([]byte, error)
	// ReadDir returns the entry names of the directory name below /proc.
	ReadDir func(name string) ([]string, error)
	// PidfdOpen opens a handle of process pid.
	PidfdOpen func(pid int) (Pidfd, error)
}

// HelperIO is what the helper reads from its start.
type HelperIO struct {
	// Environ is the environment of the process. It must be empty.
	Environ []string
	// Sys holds the calls of the helper.
	Sys HelperSystem
}

// HelperMain runs the helper with the arguments args, which follow the program
// name. It returns 0, or 1 after one line on stderr.
func HelperMain(args []string, stderr io.Writer, in *HelperIO) int {
	if err := run(args, in); err != nil {
		// A write error of the standard error has no other way out: the exit
		// code carries the failure.
		if _, werr := fmt.Fprintln(stderr, "dustpan-sweep-helper: "+oneLine(err.Error())); werr != nil {
			return 1
		}

		return 1
	}

	return 0
}

// oneLine replaces each control character, so that the answer is one line.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return '?'
		}

		return r
	}, s)
}

// CheckHelperArgs returns the mode of an argument list, or ErrHelperArgs. It accepts
// "pid1" and "subreaper" and nothing else.
func CheckHelperArgs(args []string) (string, error) {
	if len(args) != 1 || (args[0] != HelperModePID1 && args[0] != HelperModeSubreaper) {
		return "", ErrHelperArgs
	}

	return args[0], nil
}

// run checks the start, hardens the process and does the sweep.
func run(args []string, in *HelperIO) error {
	// Defense in depth: the launcher checks the argument list in Parse and
	// starts the helper with an empty environment; these checks stay so that
	// a changed start path cannot give the helper another list or a variable
	// such as LD_PRELOAD.
	mode, err := CheckHelperArgs(args)
	if err != nil {
		return err
	}

	if len(in.Environ) != 0 {
		return ErrHelperEnvironment
	}

	if err = in.Sys.SetNoNewPrivs(); err != nil {
		return fmt.Errorf("%w: no_new_privs: %w", ErrHelperHarden, err)
	}

	if err = in.Sys.SetNotDumpable(); err != nil {
		return fmt.Errorf("%w: dumpable: %w", ErrHelperHarden, err)
	}

	// Defense in depth: the launcher starts the helper with Setsid; this
	// check stays so that a helper that a step starts by hand, in the session
	// of the step, never signals from there.
	sid, err := in.Sys.Getsid()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrHelperSession, err)
	}

	if sid != in.Sys.Getpid() {
		return fmt.Errorf("%w: session %d, process %d", ErrHelperSession, sid, in.Sys.Getpid())
	}

	if mode == HelperModePID1 {
		return doPID1(in)
	}

	return doSubreaper(in)
}

// doPID1 sends kill(-1) when the launcher is process 1.
func doPID1(in *HelperIO) error {
	if parent := in.Sys.Getppid(); parent != 1 {
		return fmt.Errorf("%w: the sweep helper refused kill(-1): its parent is process %d, not process 1",
			ErrHelperParent, parent)
	}

	err := in.Sys.KillAll()
	// The kernel gives EPERM only when no process is a target, and ESRCH when
	// none exists. The launcher proves the result with its own scan.
	if err != nil && !errors.Is(err, syscall.ESRCH) && !errors.Is(err, syscall.EPERM) {
		return fmt.Errorf("signal every process of the step user: %w", err)
	}

	return nil
}

// entry is one process of a scan.
type entry struct {
	pid, ppid int
	start     uint64
	zombie    bool
}

// doSubreaper ends each child of the launcher that is not the helper.
func doSubreaper(in *HelperIO) error {
	parent := in.Sys.Getppid()
	if parent == 1 {
		return fmt.Errorf("%w: the sweep helper refused the walk: its parent is process 1", ErrHelperParent)
	}

	self := in.Sys.Getpid()
	walker := New(walkSys{in: in})

	entries, err := scan(in)
	if err != nil {
		return err
	}

	for _, e := range entries {
		// Authorize at the point of use: only a child of the launcher is a
		// target, and never the helper itself.
		if e.ppid != parent || e.pid == self || e.zombie {
			continue
		}

		if now := in.Sys.Getppid(); now != parent {
			return fmt.Errorf(
				"%w: its parent changed from process %d to process %d",
				ErrHelperParentChanged,
				parent,
				now,
			)
		}

		kerr := walker.Kill(e.pid, e.start)
		// A process of another user gives EPERM: the launcher ends it and
		// proves the result with its own scan.
		if kerr != nil && !errors.Is(kerr, ErrGone) && !errors.Is(kerr, ErrIdentity) &&
			!errors.Is(kerr, syscall.EPERM) {
			return fmt.Errorf("end process %d: %w", e.pid, kerr)
		}
	}

	return nil
}

// walkSys gives the calls of the helper to the walker.
type walkSys struct{ in *HelperIO }

func (w walkSys) StartTime(pid int) (uint64, error) {
	data, err := w.in.Sys.ReadFile(strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, fmt.Errorf("read the stat file of process %d: %w", pid, err)
	}

	e, err := parseStat(pid, data)
	if err != nil {
		return 0, err
	}

	return e.start, nil
}

func (w walkSys) Open(pid int) (Pidfd, error) {
	fd, err := w.in.Sys.PidfdOpen(pid)
	if err != nil {
		return fd, fmt.Errorf("open a handle of process %d: %w", pid, err)
	}

	return fd, nil
}

// scan lists the processes of /proc. An entry whose name is not a decimal
// number above 0 is no process. A process that ends during the scan is gone.
func scan(in *HelperIO) ([]entry, error) {
	names, err := in.Sys.ReadDir(".")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrHelperProc, err)
	}

	var out []entry

	for _, name := range names {
		pid, ok := procPID(name)
		if !ok {
			continue
		}

		data, err := in.Sys.ReadFile(name + "/stat")
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
				continue
			}

			return nil, fmt.Errorf("%w: process %d: %w", ErrHelperProc, pid, err)
		}

		e, err := parseStat(pid, data)
		if err != nil {
			return nil, err
		}

		out = append(out, e)
	}

	return out, nil
}

// procPID returns the process ID of a /proc entry name: a decimal number
// above 0 that fits an int.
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

// statStartField is the index of the start time in the fields after the comm
// name, which begin at field 3.
const statStartField = 19

// parseStat reads the state, the parent and the start time from a stat file.
// The comm field can hold spaces and parentheses, so the parse starts after
// the last ')'.
func parseStat(pid int, data []byte) (entry, error) {
	_, tail, found := strings.CutLast(string(data), ")")
	if !found {
		return entry{}, fmt.Errorf("%w: process %d has no comm", ErrHelperProc, pid)
	}

	rest := strings.Fields(tail)
	if len(rest) <= statStartField {
		return entry{}, fmt.Errorf("%w: process %d has a short stat file", ErrHelperProc, pid)
	}

	ppid, err := strconv.Atoi(rest[1])
	if err != nil {
		return entry{}, fmt.Errorf("%w: the parent of process %d is not a number", ErrHelperProc, pid)
	}

	start, err := strconv.ParseUint(rest[statStartField], 10, 64)
	if err != nil {
		return entry{}, fmt.Errorf("%w: the start time of process %d is not a number", ErrHelperProc, pid)
	}

	return entry{pid: pid, ppid: ppid, start: start, zombie: rest[0] == "Z"}, nil
}
