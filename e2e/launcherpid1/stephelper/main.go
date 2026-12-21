// Command stephelper is the program "tofu" of the test image of the launcher
// PID 1 steps of the e2e suite (e2e/testdata/launcher-pid1/Dockerfile). The
// jobs API gives only the fixed steps "tofu init" and "tofu plan", so the
// image puts this program on its PATH as tofu. No release ships it.
//
// The first argument selects the action: "init" runs the test mode, "plan"
// writes the plan file that the plan step declares, and any other argument is
// refused. The test mode is one line
// of the read-only file /step-helper-mode, which the test mounts:
//
//   - setsid-child: start a child in its own session, write its process ID
//     and end, so that the child stays after the step.
//   - double-fork: start a child that starts a grandchild in its own session
//     and ends, so that the grandchild stays as a daemon after the step.
//   - marker <file>: start a child in its own session, write its process ID,
//     write the file, then wait, so that the step still runs.
//   - term-pid1: send SIGTERM to process 1, the launcher, then wait.
//
// A refusal writes its reason to standard error and starts nothing. run
// returns the exit code 2 for it, but main returns, so the process exits 0:
// only cmd/ may exit with a code.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	// modePath is the file of the test mode.
	modePath = "/step-helper-mode"
	// maxModeSize is the largest file of the test mode, in bytes.
	maxModeSize = 4096
	// childName is Args[0] of a child that the helper starts.
	childName = "step-helper-child"
	// selfExe is the program of each child: the helper itself.
	selfExe = "/proc/self/exe"
	// exitFailed is the code of a failed action.
	exitFailed = 1
	// exitRefused is the code of a refusal.
	exitRefused = 2
	// stepWait is the longest wait of the modes marker and term-pid1. The
	// launcher stops the step or ends the namespace first.
	stepWait = 60 * time.Second
	// childWait is the longest life of a child. The sweep ends it first.
	childWait = 10 * time.Minute
	// planFile is the output that the plan step declares. The launcher fails
	// the phase when it does not exist.
	planFile = "tfplan"
	// markerPerm is the mode of the marker file and of the plan file.
	markerPerm = 0o600
)

// The child roles.
const (
	roleSleep  = "sleep"
	roleDaemon = "daemon"
)

// The test modes.
const (
	modeSetsidChild = "setsid-child"
	modeDoubleFork  = "double-fork"
	modeMarker      = "marker"
	modeTermPID1    = "term-pid1"
)

// The lengths of the argument list of a step and of the marker mode.
const (
	stepArgs    = 2
	markerWords = 2
)

// errRefused marks the reason of a refusal.
var errRefused = errors.New("refused")

// child is a child that the helper starts from its own program.
type child struct {
	role   string
	setsid bool
	// output is the standard output of the child; nil gives none.
	output io.Writer
	// wait makes start wait for the end of the child.
	wait bool
}

// system holds the calls of the helper that start, signal, write or wait.
type system struct {
	readMode  func() ([]byte, error)
	start     func(c child) (int, error)
	kill      func(pid int, sig syscall.Signal) error
	writeFile func(name string, data []byte) error
	wait      func(ctx context.Context, d time.Duration)
}

func main() {
	// The code is for the tests of run: the process exits 0 also after a
	// refusal, which run wrote to standard error.
	_ = run(context.Background(), os.Args, os.Stdout, os.Stderr, realSystem())
}

// run runs the helper with the argument list argv and returns its exit code.
func run(ctx context.Context, argv []string, stdout, stderr io.Writer, sys system) int {
	err := dispatch(ctx, argv, stdout, sys)
	if err == nil {
		return 0
	}

	// A refusal that the helper cannot write is a failure: the exit code 2
	// always comes with its reason.
	if _, writeErr := io.WriteString(stderr, "step-helper: "+err.Error()+"\n"); writeErr != nil {
		return exitFailed
	}

	if errors.Is(err, errRefused) {
		return exitRefused
	}

	return exitFailed
}

// dispatch selects the action of argv.
func dispatch(ctx context.Context, argv []string, stdout io.Writer, sys system) error {
	if len(argv) == 0 {
		return fmt.Errorf("%w: no argument list", errRefused)
	}

	if argv[0] == childName {
		return runChild(ctx, argv[1:], stdout, sys)
	}

	if len(argv) < stepArgs {
		return fmt.Errorf("%w: give the action init or plan", errRefused)
	}

	switch argv[1] {
	case "plan":
		if err := sys.writeFile(planFile, []byte("plan\n")); err != nil {
			return fmt.Errorf("write the plan file: %w", err)
		}

		return nil
	case "init":
		return runMode(ctx, stdout, sys)
	default:
		return fmt.Errorf("%w: unknown action %q; give init or plan", errRefused, cut(argv[1]))
	}
}

// runChild runs the role of a child.
func runChild(ctx context.Context, args []string, stdout io.Writer, sys system) error {
	if len(args) != 1 {
		return fmt.Errorf("%w: a child takes one role", errRefused)
	}

	switch args[0] {
	case roleSleep:
		sys.wait(ctx, childWait)

		return nil
	case roleDaemon:
		pid, err := sys.start(child{role: roleSleep, setsid: true, output: nil, wait: false})
		if err != nil {
			return fmt.Errorf("start the daemon: %w", err)
		}

		if _, err := fmt.Fprintf(stdout, "daemon %d\n", pid); err != nil {
			return fmt.Errorf("write the process ID of the daemon: %w", err)
		}

		return nil
	default:
		return fmt.Errorf("%w: unknown child role %q", errRefused, cut(args[0]))
	}
}

// mode is a checked test mode.
type mode struct {
	name string
	file string
}

// runMode reads the test mode, checks it and runs it.
func runMode(ctx context.Context, stdout io.Writer, sys system) error {
	m, err := readMode(sys)
	if err != nil {
		return err
	}

	switch m.name {
	case modeSetsidChild:
		return startSleeper(stdout, sys)
	case modeDoubleFork:
		if _, err := sys.start(child{role: roleDaemon, setsid: false, output: stdout, wait: true}); err != nil {
			return fmt.Errorf("start the first child: %w", err)
		}

		return nil
	case modeMarker:
		if err := startSleeper(stdout, sys); err != nil {
			return err
		}

		if err := sys.writeFile(m.file, []byte("started\n")); err != nil {
			return fmt.Errorf("write the marker: %w", err)
		}

		sys.wait(ctx, stepWait)

		return nil
	default: // modeTermPID1: parseMode allows no other name.
		if err := sys.kill(1, syscall.SIGTERM); err != nil {
			return fmt.Errorf("send SIGTERM to process 1: %w", err)
		}

		sys.wait(ctx, stepWait)

		return nil
	}
}

// startSleeper starts a child in its own session and writes its process ID.
func startSleeper(stdout io.Writer, sys system) error {
	pid, err := sys.start(child{role: roleSleep, setsid: true, output: nil, wait: false})
	if err != nil {
		return fmt.Errorf("start the child: %w", err)
	}

	if _, err := fmt.Fprintf(stdout, "child %d\n", pid); err != nil {
		return fmt.Errorf("write the process ID of the child: %w", err)
	}

	return nil
}

// readMode reads the file of the test mode and checks it: one line of at most
// maxModeSize bytes.
func readMode(sys system) (mode, error) {
	raw, err := sys.readMode()
	if err != nil {
		return mode{}, fmt.Errorf("%w: read %s: %w", errRefused, modePath, err)
	}

	switch {
	case len(raw) == 0:
		return mode{}, fmt.Errorf("%w: %s is empty", errRefused, modePath)
	case len(raw) > maxModeSize:
		return mode{}, fmt.Errorf("%w: %s has more than %d bytes", errRefused, modePath, maxModeSize)
	}

	line := strings.TrimSuffix(string(raw), "\n")
	if strings.ContainsAny(line, "\n\r\x00") {
		return mode{}, fmt.Errorf("%w: %s has more than one line", errRefused, modePath)
	}

	return parseMode(line)
}

// parseMode checks the line of a test mode against the allowlist.
func parseMode(line string) (mode, error) {
	switch line {
	case modeSetsidChild, modeDoubleFork, modeTermPID1:
		return mode{name: line, file: ""}, nil
	}

	words := strings.Split(line, " ")
	if len(words) == markerWords && words[0] == modeMarker && isMarkerFile(words[1]) {
		return mode{name: modeMarker, file: words[1]}, nil
	}

	return mode{}, fmt.Errorf("%w: unknown mode %q", errRefused, cut(line))
}

// isMarkerFile reports whether name is a clean absolute path of a file.
func isMarkerFile(name string) bool {
	return filepath.IsAbs(name) && filepath.Clean(name) == name && name != "/"
}

// cut shortens a value for a message.
func cut(s string) string {
	const most = 64
	if len(s) > most {
		return s[:most] + "..."
	}

	return s
}

// realSystem returns the calls of the kernel.
func realSystem() system {
	return system{
		readMode:  readModeFile,
		start:     startChild,
		kill:      syscall.Kill,
		writeFile: func(name string, data []byte) error { return os.WriteFile(name, data, markerPerm) },
		wait: func(ctx context.Context, d time.Duration) {
			waitCtx, cancel := context.WithTimeout(ctx, d)
			defer cancel()

			<-waitCtx.Done()
		},
	}
}

// readModeFile reads at most one byte more than maxModeSize of the mode file.
func readModeFile() ([]byte, error) {
	f, err := os.Open(modePath)
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}

	raw, readErr := io.ReadAll(io.LimitReader(f, maxModeSize+1))
	if err := errors.Join(readErr, f.Close()); err != nil {
		return nil, fmt.Errorf("read: %w", err)
	}

	return raw, nil
}

// startChild starts the helper itself as a child with the role of c, with an
// argument list and no variable.
func startChild(c child) (int, error) {
	attr := new(syscall.SysProcAttr)
	attr.Setsid = c.setsid

	cmd := &exec.Cmd{
		Path: selfExe, Args: []string{childName, c.role}, Env: []string{}, Dir: "/", Stdin: nil, Stdout: c.output,
		Stderr: nil, ExtraFiles: nil, SysProcAttr: attr, Process: nil, ProcessState: nil, Err: nil, Cancel: nil,
		WaitDelay: 0,
	}

	if !c.wait {
		if err := cmd.Start(); err != nil {
			return 0, fmt.Errorf("start %s: %w", c.role, err)
		}

		return cmd.Process.Pid, nil
	}

	if err := cmd.Run(); err != nil {
		return 0, fmt.Errorf("run %s: %w", c.role, err)
	}

	return cmd.ProcessState.Pid(), nil
}
