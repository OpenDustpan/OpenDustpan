package run

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// ErrStepRefused reports a step that the launcher does not start. The
// phase fails with the reason.
var ErrStepRefused = errors.New("the launcher does not start the step")

// checkedCommand is an argument list that passed CheckCommand. Only the
// constructor makes a value.
type checkedCommand struct {
	args []string
}

// CheckCommand returns the checked command of args, or a refusal. The
// program is a bare name or a clean absolute path.
func CheckCommand(args []string) (checkedCommand, error) {
	if err := CheckStepArgs(args); err != nil {
		return checkedCommand{}, err
	}

	if len(args) == 0 || args[0] == "" {
		return checkedCommand{}, fmt.Errorf("%w: the step has no program", ErrStepRefused)
	}

	prog := args[0]

	switch {
	case filepath.IsAbs(prog) && filepath.Clean(prog) != prog:
		return checkedCommand{}, fmt.Errorf("%w: the program of the step is not a clean absolute path", ErrStepRefused)
	case !filepath.IsAbs(prog) && strings.ContainsRune(prog, '/'):
		return checkedCommand{}, fmt.Errorf("%w: the program of the step is not a bare name or an absolute path",
			ErrStepRefused)
	default:
		return checkedCommand{args: slices.Clone(args)}, nil
	}
}

// command returns the process of the step: its program, its arguments, its
// directory and its environment. It starts nothing.
func (r *phaseRun) command(step *protocol.Step) (*exec.Cmd, error) {
	// Defense in depth: the server stores only the roles tool and hook;
	// this check stays so that an unknown role from another release fails
	// closed and never runs as a hook.
	if step.Role != string(job.RoleTool) && step.Role != string(job.RoleHook) {
		return nil, fmt.Errorf("%w: the role of the step is not tool or hook", ErrStepRefused)
	}

	checked, err := CheckCommand(step.Args)
	if err != nil {
		return nil, err
	}

	prog, err := r.program(checked.args)
	if err != nil {
		return nil, err
	}

	dir, err := r.workDir(step.Dir)
	if err != nil {
		return nil, err
	}

	env, err := r.stepEnv(step, nil)
	if err != nil {
		return nil, err
	}

	// No shell: the program gets the argument list as it is. The path is
	// absolute, so no lookup runs at the start. The standard input is the
	// null device.
	//
	// The path is not a constant because the launcher exists to run the
	// program that a step names. Before this point the launcher checked it:
	// a known role (tool or hook), a clean absolute path or a bare name
	// found in an absolute directory of the PATH of the image (program,
	// lookPath), no NUL byte in any argument, a directory inside the
	// checkout (stepDir), and an environment from BuildEnv. It runs the
	// argument list with no shell. Each check has a hostile-input test in
	// refusal_test.go.
	// nosemgrep: go.lang.security.audit.dangerous-exec-cmd.dangerous-exec-cmd
	return &exec.Cmd{
		Path: prog, Args: checked.args, Env: env, Dir: dir, Stdin: nil, Stdout: nil, Stderr: nil, ExtraFiles: nil,
		SysProcAttr: r.stepAttr(), Process: nil, ProcessState: nil, Err: nil, Cancel: nil, WaitDelay: 0,
	}, nil
}

// toolEnv holds the variables that a tool step gets from its credentials: the
// path of the helper socket and the paths of its credential files. Each value
// is a path, never a credential. A nil toolEnv adds nothing.
type toolEnv struct {
	// socket is the path of the helper socket.
	socket string
	// files are the variables of the credential files, with their paths.
	files map[string]string
}

// stepEnv returns the environment of the step. A tool step with credentials
// passes tool: BuildEnv checks its variables like the others.
func (r *phaseRun) stepEnv(step *protocol.Step, tool *toolEnv) ([]string, error) {
	a := &r.sess.Assignment
	dustpan := map[string]string{
		launcher.EnvJob: a.Job, launcher.EnvPhase: a.Phase, launcher.EnvStep: step.Name, launcher.EnvUnit: a.Unit,
		launcher.EnvNamespace: a.Namespace, launcher.EnvServer: a.ServerURL,
	}

	var files map[string]string

	if tool != nil {
		dustpan[launcher.EnvHelperSocket] = tool.socket
		files = tool.files
	}

	env, err := launcher.BuildEnv(launcher.EnvInput{
		Path: r.cfg.Path, Home: r.home, Tmp: r.tmp, Dustpan: dustpan, Step: step.Env, Tool: files,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: the environment of the step is not valid: %w", ErrStepRefused, err)
	}

	return env, nil
}

// stepAttr returns the attributes of the step process: its own session, and the
// credential of the step identity. The credential is nil for the user of the
// launcher.
func (r *phaseRun) stepAttr() *syscall.SysProcAttr {
	attr := sysProcAttr()
	attr.Credential = r.identity.credential()

	return attr
}

// program returns the absolute path of the program of the argument list
// args: a clean absolute path, or a bare name in an absolute directory of
// the PATH of the image.
//
// Defense in depth: the server checks the argument list of each step when
// it stores it; this check stays so that an assignment from another
// release never starts a relative path or reaches a shell.
func (r *phaseRun) program(args []string) (string, error) {
	if len(args) == 0 || args[0] == "" {
		return "", fmt.Errorf("%w: the step has no program", ErrStepRefused)
	}

	for _, a := range args {
		if strings.ContainsRune(a, 0) {
			return "", fmt.Errorf("%w: an argument of the step holds a NUL byte", ErrStepRefused)
		}
	}

	prog := args[0]

	if filepath.IsAbs(prog) {
		if filepath.Clean(prog) != prog {
			return "", fmt.Errorf("%w: the program of the step is not a clean absolute path", ErrStepRefused)
		}

		return prog, nil
	}

	if strings.ContainsRune(prog, '/') {
		return "", fmt.Errorf("%w: the program of the step is not a bare name or an absolute path", ErrStepRefused)
	}

	return lookPath(prog, r.cfg.Path)
}

// lookPath finds the program name in the absolute directories of path.
func lookPath(name, path string) (string, error) {
	for _, dir := range filepath.SplitList(path) {
		if !filepath.IsAbs(dir) {
			continue
		}

		candidate := filepath.Join(dir, name)

		info, err := os.Stat(candidate)
		if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return candidate, nil
		}
	}

	return "", fmt.Errorf("%w: the program %s is not on the PATH of the image", ErrStepRefused, name)
}

// workDir returns the working directory of a step with the directory dir. With a
// source, dir is in the directory of the code location.
func (r *phaseRun) workDir(dir string) (string, error) {
	src := r.sess.Assignment.Source
	if src == nil || src.Directory == "" {
		return r.stepDir(dir)
	}

	// Each part is checked alone: together, a step directory such as ../other
	// would leave the directory of the code location and stay in the checkout.
	// Defense in depth: stepDir refuses a joined path outside the checkout too. The
	// check of the first part stays so that it does not rely on that one.
	if !filepath.IsLocal(src.Directory) || (dir != "" && !filepath.IsLocal(dir)) {
		return "", fmt.Errorf("%w: the directory of the step is not inside the code location", ErrStepRefused)
	}

	return r.stepDir(filepath.Join(src.Directory, dir))
}

// stepDir returns the working directory of the step: dir in the checkout.
// It refuses a directory outside the checkout, also through a link.
func (r *phaseRun) stepDir(dir string) (string, error) {
	if dir == "" {
		return r.checkout, nil
	}

	// Defense in depth: with a step user the step child refuses a directory
	// outside the checkout, and with none os.OpenRoot does; this check stays so
	// that a path out of the checkout never reaches the child or the root.
	if !filepath.IsLocal(dir) {
		return "", fmt.Errorf("%w: the directory of the step is not inside the checkout", ErrStepRefused)
	}

	// With a step user, the checkout has mode 0700 and the step user owns it,
	// so the launcher cannot open it: the step child checks the directory.
	if r.identity.hasStepUser() {
		path, err := r.identity.stepDir(r.checkout, dir)
		if err != nil {
			return "", fmt.Errorf(
				"%w: the directory of the step is not a directory inside the checkout",
				ErrStepRefused,
			)
		}

		return path, nil
	}

	root, err := os.OpenRoot(r.checkout)
	if err != nil {
		return "", fmt.Errorf("%w: the checkout is not readable", ErrStepRefused)
	}

	info, err := root.Stat(dir)
	if closeErr := root.Close(); closeErr != nil {
		r.log.Warn("close the checkout", slog.Any("error", closeErr))
	}

	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("%w: the directory of the step is not a directory inside the checkout", ErrStepRefused)
	}

	return filepath.Join(r.checkout, dir), nil
}
