package run

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"syscall"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
)

// helperExePath is the program of the sweep helper: the launcher binary that
// runs now, by the link of the kernel. It is never a path that a step can
// write, for example the directory of "copy --dest" with mode 0777. A file
// named dustpan-sweep-helper on PATH does not run.
const helperExePath = "/proc/self/exe"

// errSweepHelper reports a sweep helper that did not end the processes of the
// step user.
var errSweepHelper = errors.New("the sweep helper did not end the processes of the step user")

// helperExit is how the sweep helper ended.
type helperExit struct {
	// Code is the exit code, when Signal is 0.
	Code int
	// Signal is the signal that ended the helper, or 0.
	Signal syscall.Signal
}

// helperProc is a started sweep helper. The launcher cannot signal it: it has
// no CAP_KILL for the step user.
type helperProc struct {
	// PID is the process ID of the helper.
	PID int
	// Start is the start time of the helper that the launcher read from its
	// stat file after the start.
	Start uint64
	// Wait blocks until the helper ended and returns how. It does not reap the
	// helper, so that the helper stays a zombie child for the visibility check.
	Wait func() (helperExit, error)
	// Done runs once, after the launcher reaped the helper. It releases the
	// handles of the start.
	Done func() error
}

// helperRunner starts the sweep helper. It is a struct of functions: a test
// gives a fake.
type helperRunner struct {
	// Start starts the helper with the argument list mode ("pid1" or
	// "subreaper").
	Start func(mode string) (*helperProc, error)
}

// helperCmd returns the command of the sweep helper for the argument list
// mode. Each field is a guard with its own test:
//   - Path is /proc/self/exe, never a path that a step can write;
//   - Args[0] is the name of the helper, which the launcher selects by;
//   - Env is not nil and is empty, so no variable such as LD_PRELOAD;
//   - the credential is the step user with an empty list of groups;
//   - Setsid and Pdeathsig SIGKILL come from sysProcAttr.
func helperCmd(cred *syscall.Credential, mode string) *exec.Cmd {
	attr := sysProcAttr()
	attr.Credential = cred

	// The path is a constant and the arguments are an allowlisted constant:
	// no value from outside reaches the command.
	// nosemgrep: go.lang.security.audit.dangerous-exec-cmd.dangerous-exec-cmd
	return &exec.Cmd{
		Path: helperExePath, Args: []string{launcher.SweepHelper, mode}, Env: []string{}, Dir: "",
		Stdin: nil, Stdout: nil, Stderr: nil, ExtraFiles: nil, SysProcAttr: attr,
		Process: nil, ProcessState: nil, Err: nil, Cancel: nil, WaitDelay: 0,
	}
}

// newHelperRunner returns the runner that starts the real helper as the step
// user of id, or nil when id has no step user.
func newHelperRunner(id stepIdentity, sys procSys) *helperRunner {
	if !id.hasStepUser() {
		return nil
	}

	return &helperRunner{Start: func(mode string) (*helperProc, error) {
		return startSweepHelper(helperCmd(id.credential(), mode), sys)
	}}
}

// startSweepHelper starts cmd and reads the start time of the helper. The standard
// error of the helper goes to /dev/null: the exit code carries the failure,
// and the launcher cannot trust a line from the process of the step user.
func startSweepHelper(cmd *exec.Cmd, sys procSys) (*helperProc, error) {
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start the sweep helper: %w", err)
	}

	pid := cmd.Process.Pid

	data, err := sys.proc().ReadFile(strconv.Itoa(pid) + "/stat")
	if err == nil {
		var e procEntry

		if e, err = parseSweepStat(pid, data); err == nil {
			return newHelperProc(pid, e.start, cmd), nil
		}
	}

	// The helper started but the launcher cannot read its start time. It
	// cannot prove the helper, so it fails closed. The helper ends itself:
	// it runs one pass, and Pdeathsig ends it when the launcher ends.
	return nil, fmt.Errorf("read the start time of the sweep helper: %w", err)
}

// runHelper runs the sweep helper for one round: start, wait under the rest of
// the bound, and the check of its end. It returns the helper to reap, or nil. The caller checks
// that c.helper is not nil.
func (c *sweepCore) runHelper(ctx context.Context, mode string, st *sweepState) (*helperProc, error) {
	h, err := c.helper.Start(mode)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errSweepHelper, err)
	}

	type ended struct {
		exit helperExit
		err  error
	}

	done := make(chan ended, 1)

	go func() {
		exit, werr := h.Wait()
		done <- ended{exit: exit, err: werr}
	}()

	left := max(maxSweepTime-c.now().Sub(st.started), 0)
	timer := time.NewTimer(left)

	defer timer.Stop()

	select {
	case e := <-done:
		if e.err != nil {
			return h, fmt.Errorf("%w: wait: %w", errSweepHelper, e.err)
		}

		return h, checkHelperExit(e.exit)
	case <-timer.C:
		// The launcher cannot signal the helper. The goroutine ends when the
		// helper ends, or at the latest when the launcher ends.
		return nil, fmt.Errorf("%w: it did not end in the rest of the bound", errSweepHelper)
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: %w", errSweepHelper, ctx.Err())
	}
}

// checkHelperExit fails closed on any end of the helper but exit code 0.
func checkHelperExit(e helperExit) error {
	if e.Signal != 0 {
		return fmt.Errorf("%w: it ended with signal %d", errSweepHelper, int(e.Signal))
	}

	if e.Code != 0 {
		return fmt.Errorf("%w: it ended with exit code %d", errSweepHelper, e.Code)
	}

	return nil
}
