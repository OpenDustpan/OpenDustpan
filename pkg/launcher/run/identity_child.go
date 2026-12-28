package run

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// helperBound is the longest wait of the launcher for the step child, and for
// the step command after the group kill. At the bound the launcher fails
// closed with the reason helper.
const helperBound = 5 * time.Second

// childWait is the longest wait for the step child.
const childWait = helperBound

// errHelperBound reports a helper or a step command that did not end in its
// bound.
var errHelperBound = errors.New("a helper did not end in its bound")

// childErrBytes is the most that the launcher keeps of the standard error of
// the child.
const childErrBytes = 512

// capped is a writer that keeps the first childErrBytes bytes.
type capped struct {
	buf bytes.Buffer
}

func (c *capped) Write(p []byte) (int, error) {
	if room := childErrBytes - c.buf.Len(); room > 0 {
		c.buf.Write(p[:min(room, len(p))])
	}

	return len(p), nil
}

// childCmd returns the command of the step child with the arguments args, the standard
// input stdin and the standard output stdout, as the step user.
// The start follows the rules of the child: an empty environment, the
// credential of the step user with an empty list of groups, its own session,
// SIGKILL when the launcher ends, and no other descriptor than files, from 3 up.
//
// The launcher cannot signal the child, because it has no CAP_KILL. So each caller
// bounds its wait and fails closed.
func (s stepIdentity) childCmd(
	args []string, stdin io.Reader, stdout, stderr io.Writer, files []*os.File,
) *exec.Cmd {
	attr := sysProcAttr()
	attr.Credential = s.credential()

	// The path is the launcher itself, not a value from outside: it is a
	// constant, and a test changes it on its own identity.
	// nosemgrep: go.lang.security.audit.dangerous-exec-cmd.dangerous-exec-cmd
	return &exec.Cmd{
		Path: s.exe, Args: append([]string{launcher.StepChild}, args...), Env: []string{}, Dir: "",
		Stdin: stdin, Stdout: stdout, Stderr: stderr, ExtraFiles: files, SysProcAttr: attr,
		Process: nil, ProcessState: nil, Err: nil, Cancel: nil, WaitDelay: 0,
	}
}

// runChild starts the command of childCmd and waits for it. The wait stops at
// childWait. The child ends itself and Pdeathsig covers the end of the launcher.
func (s stepIdentity) runChild(args []string, stdin io.Reader, stdout io.Writer) error {
	var errOut capped

	cmd := s.childCmd(args, stdin, stdout, &errOut, nil)

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("%w: start: %w", ErrStepChild, err)
	}

	done := make(chan error, 1)

	go func() { done <- cmd.Wait() }()

	timer := time.NewTimer(childWait)
	defer timer.Stop()

	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("%w: %s", ErrStepChild, childMessage(&errOut, err))
		}

		return nil
	case <-timer.C:
		return fmt.Errorf("%w: %w: it did not end in %s%s", ErrStepChild, errHelperBound, childWait, errSuffix(&errOut))
	}
}

// errSuffix returns what the child wrote to its standard error, for a message.
func errSuffix(errOut *capped) string {
	if line := bytes.TrimSpace(errOut.buf.Bytes()); len(line) != 0 {
		return ": " + oneLine(string(line))
	}

	return ""
}

// childMessage returns the one line of the child, or the error of its wait.
func childMessage(errOut *capped, err error) string {
	if line := bytes.TrimSpace(errOut.buf.Bytes()); len(line) != 0 {
		return oneLine(string(line))
	}

	return err.Error()
}

// oneLine returns s with each control character replaced by '?', so that the
// text of the child is one line in a reason, a log and an audit record.
//
// Defense in depth: the child makes its answer one line already; this layer
// stays so that a child that lies, or a changed child, cannot put a second
// line into a refusal reason or a log of the launcher. It does not rely on the
// check of the child.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return '?'
		}

		return r
	}, s)
}

// mkdir makes the directory name in parent with mode 0700 and the owner of the
// steps. With a step user, the child makes it with umask 0077 and refuses an
// entry that exists. Then the launcher checks the directory again with Lstat.
func (s stepIdentity) mkdir(parent *os.Root, name string) error {
	if s.user == nil {
		if err := parent.Mkdir(name, ownerMode); err != nil {
			return fmt.Errorf("%w: %w", ErrStepOwner, err)
		}
	} else if err := s.runChild([]string{"mkdir", parent.Name(), name}, nil, io.Discard); err != nil {
		return mapMkdirError(err)
	}

	// Defense in depth: the child checks the owner and the mode of its new
	// directory with fstat; this check stays so that a child that lies, or a
	// swap between the two, cannot give the step a directory of another user.
	return s.checkDir(parent, name)
}

// ownerMode is the mode of each directory that the launcher or the child makes
// for the steps.
const ownerMode = 0o700

// mapMkdirError gives an EACCES of the child the work directory sentinel, and
// each other failure the owner sentinel.
func mapMkdirError(err error) error {
	if errors.Is(err, syscall.EACCES) || strings.Contains(err.Error(), syscall.EACCES.Error()) {
		return fmt.Errorf("%w: %w", ErrStepUserWorkDir, err)
	}

	return fmt.Errorf("%w: %w", ErrStepOwner, err)
}

// checkDir checks that name in parent is a directory with mode 0700 and the
// owner of the steps, with no following of a link.
func (s stepIdentity) checkDir(parent *os.Root, name string) error {
	info, err := parent.Lstat(name)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrStepOwner, err)
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || info.Mode().Type() != os.ModeDir || info.Mode().Perm() != ownerMode ||
		info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 ||
		st.Uid != s.owner().UID || (s.user != nil && st.Gid != s.owner().GID) {
		return fmt.Errorf("%w: use a directory that the step user owns with mode 0700", ErrStepOwner)
	}

	return nil
}

// remove removes the directory name in parent and what it holds.
func (s stepIdentity) remove(parent *os.Root, name string) error {
	if s.user == nil {
		if err := stepchild.RemoveAll(parent, name); err != nil {
			return fmt.Errorf("%w: %w", ErrStepDirRemove, err)
		}

		return nil
	}

	if err := s.runChild([]string{"remove", parent.Name(), name}, nil, io.Discard); err != nil {
		return fmt.Errorf("%w: %w", ErrStepDirRemove, err)
	}

	return nil
}

// stepDir checks the working directory dir of a step in the checkout, as the
// step user, and returns its path. The checkout is a directory of the step
// user, so the launcher cannot read it: the child answers.
func (s stepIdentity) stepDir(checkout, dir string) (string, error) {
	// The answer is the path of the code location and of the step together, so it can be
	// longer than a message.
	var out answer

	if err := s.runChild([]string{"read", checkout, dir}, nil, &out); err != nil {
		return "", err
	}

	// Defense in depth: the child refuses a directory outside the checkout in
	// its own argument check and its read check; this check stays so that a
	// child that lies, or a changed child, cannot make the launcher run the
	// step in another directory. It does not rely on the checks of the child.
	if out.buf.String() != dir {
		return "", fmt.Errorf("%w: the child checked another directory", ErrStepChild)
	}

	return filepath.Join(checkout, dir), nil
}

// signalGroup sends the signal sig to the process group pgid through the step
// child. The launcher has no CAP_KILL, so it cannot signal the group of the
// step user itself. An empty group is success: no process is left.
func (s stepIdentity) signalGroup(pgid int, sig syscall.Signal) error {
	name := "KILL"
	if sig == syscall.SIGINT {
		name = "INT"
	}

	if err := s.runChild([]string{"group", strconv.Itoa(pgid), name}, nil, io.Discard); err != nil {
		return fmt.Errorf("%w: %w", ErrStepSignal, err)
	}

	return nil
}

// stepDirName returns the name of the directory of the step with the index, in
// the step root. It refuses an index above the cap.
func stepDirName(index int) (string, error) {
	if index < 0 || index > launcher.MaxStepIndex {
		return "", fmt.Errorf("%w: the index %d is not from 0 to %d", ErrStepOwner, index, launcher.MaxStepIndex)
	}

	return "s-" + strconv.Itoa(index), nil
}
