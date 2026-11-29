// Command dustpan-launcher is the launcher: the static binary that a
// coordinator starts for each claimed phase. It runs the steps of the phase
// as argument lists with no shell. See "Launcher" in the reference
// documentation.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"opendustpan.org/opendustpan/internal/logguard"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/helper"
	"opendustpan.org/opendustpan/pkg/launcher/run"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
)

// version is the release of the build, set with -ldflags.
var version = "dev"

// helperFailed is the exit code of a helper call that failed.
const helperFailed = 1

func main() {
	os.Exit(int(launch(os.Args, os.Stderr)))
}

// newLogger answers the logger of the launcher: text on stderr, through the
// guard that escapes hidden runes, because argv and errors can hold values
// from outside.
func newLogger(stderr io.Writer) *slog.Logger {
	return slog.New(logguard.New(slog.NewTextHandler(stderr, nil))).With(slog.String("program", launcher.Binary))
}

// launch runs one start of the binary and returns its exit code. Its
// messages go to stderr; they never hold a secret.
func launch(argv []string, stderr io.Writer) launcher.ExitCode {
	log := newLogger(stderr)

	if err := harden(); err != nil {
		log.Error("protect the launcher process", slog.Any("error", err))

		return launcher.ExitSandbox
	}

	args, err := launcher.Parse(argv)
	if err != nil {
		log.Error("read the command line", slog.Any("error", err))

		return launcher.ExitUsage
	}

	switch args.Mode {
	case launcher.ModeCopy:
		return copyMode(&args, log)
	case launcher.ModeOpenTofuHelper, launcher.ModeGitHelper:
		return helperMode(&args, log)
	case launcher.ModeRun:
		return runMode(&args, log)
	default:
		log.Error("unknown mode", slog.String("mode", string(args.Mode)))

		return launcher.ExitUsage
	}
}

// copyMode copies the binary to the destination directory.
func copyMode(args *launcher.Args, log *slog.Logger) launcher.ExitCode {
	exe, err := os.Executable()
	if err != nil {
		log.Error("find the launcher binary", slog.Any("error", err))

		return launcher.ExitInternal
	}

	if err = launcher.CopyBinary(exe, args.Dest); err != nil {
		log.Error("copy the launcher binary", slog.Any("error", err))

		return launcher.ExitInternal
	}

	return launcher.ExitOK
}

// helperMode answers one call of a tool to a credentials helper.
func helperMode(args *launcher.Args, log *slog.Logger) launcher.ExitCode {
	err := helper.Run(context.Background(), &helper.Call{
		Mode: args.Mode, Args: args.HelperArgs, Stdin: os.Stdin, Stdout: os.Stdout,
		Socket: os.Getenv(launcher.EnvHelperSocket), Dial: helper.UnixDialer,
	})
	if err != nil {
		log.Error("answer the credentials helper", slog.Any("error", err))

		return helperFailed
	}

	return launcher.ExitOK
}

// runMode runs one claimed phase.
func runMode(args *launcher.Args, log *slog.Logger) launcher.ExitCode {
	// No descriptor that the launcher inherits reaches a step. The handoff
	// pipe on descriptor 3 stays open until the launcher reads it.
	first := launcher.HandoffFD
	if args.Handoff == runner.HandoffPipe {
		first++
	}

	if err := closeOnExec(first); err != nil {
		log.Error("mark the inherited descriptors close-on-exec", slog.Any("error", err))

		return launcher.ExitSandbox
	}

	secrets, err := launcher.TmpfsVolume{}.Prepare(args.SecretsDir)
	if err != nil {
		log.Error("prepare the secrets directory", slog.Any("error", err))

		return launcher.ExitSandbox
	}

	defer removeSecrets(args.SecretsDir, secrets, log)

	handoff, code := readHandoff(args.Handoff, log)
	if code != launcher.ExitOK {
		return code
	}

	stop := make(chan struct{})
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)

	defer signal.Stop(signals)

	go func() {
		<-signals
		close(stop)
	}()

	transport, err := newTransport(args.Server)
	if err != nil {
		log.Error("read the server URL", slog.Any("error", err))

		return launcher.ExitUsage
	}

	client := &session.Client{Server: args.Server, Transport: transport, Release: release(), Now: nil}

	steps, code := prepareStepState(args.WorkDir, log)
	if code != launcher.ExitOK {
		return code
	}

	exit := run.Run(context.Background(), &run.Config{
		Client: client, Handoff: handoff, WorkDir: args.WorkDir, Path: os.Getenv("PATH"), Logger: log, Stop: stop,
		Grace: nil, RenewEvery: 0, ChunkSize: 0, FlushEvery: 0, Retry: 0, Sleep: nil,
		StepState: steps, Audit: logAudit{log: log},
	})

	if err := steps.Close(); err != nil {
		log.Error("close the step state directory", slog.Any("error", err))
	}

	return exit
}

// prepareStepState returns the step state store of runMode, or the exit code
// that stops the launcher before it runs a step. The code is ExitOK only with
// a store.
func prepareStepState(workDir string, log *slog.Logger) (*run.StepStore, launcher.ExitCode) {
	// Fail closed: no step runs without a step state that the launcher made.
	steps, err := newStepState(workDir)
	if err != nil {
		log.Error("prepare the step state directory", slog.Any("error", err))

		return nil, launcher.ExitSandbox
	}

	return steps, launcher.ExitOK
}

// stepsDir is the name of the step state directory in the work directory.
const stepsDir = "steps"

// errWorkDirRelative is the error for a work directory that is not absolute.
var errWorkDirRelative = errors.New("the work directory is not an absolute path")

// errWorkDirMissing is the error for a work directory that does not exist.
var errWorkDirMissing = errors.New("the work directory does not exist")

// errWorkDirRoot is the error for a work directory that is the file system
// root.
var errWorkDirRoot = errors.New("the work directory is the file system root")

// newStepState makes the step state directory in the work directory and
// returns the store of it. The work directory must exist. The value of
// workDir reaches no path function except os.OpenRoot: every other step is a
// call on an os.Root. A directory that it cannot make is an error.
func newStepState(workDir string) (*run.StepStore, error) {
	// Defense in depth: run.Run refuses a relative work directory too; this
	// check stays so that a new caller cannot make the directory relative to
	// the current directory.
	if !filepath.IsAbs(workDir) {
		return nil, fmt.Errorf("%w: %q; set --work-dir to an absolute path", errWorkDirRelative, workDir)
	}

	// The root of the file system is never a work directory: the store would
	// hold the state of a claim next to the files of the host.
	if filepath.Clean(workDir) == string(filepath.Separator) {
		return nil, fmt.Errorf("%w: %q; set --work-dir to another directory", errWorkDirRoot, workDir)
	}

	work, err := os.OpenRoot(workDir)
	if errors.Is(err, os.ErrNotExist) {
		// Fail closed: the launcher makes no work directory. The operator makes
		// it before the launcher starts.
		return nil, fmt.Errorf("%w: %q does not exist; make it before the launcher starts, or set --work-dir",
			errWorkDirMissing, workDir)
	}

	if err != nil {
		return nil, fmt.Errorf("open the work directory %q; check --work-dir: %w", workDir, err)
	}

	// A failure to close the work root takes the same path as a failure to
	// open the steps root: the launcher returns the error and keeps no root.
	steps, err := openSteps(work, workDir)
	if err = errors.Join(err, closeRoot(work)); err != nil {
		return nil, errors.Join(err, closeRoot(steps))
	}

	return run.NewStepState(steps), nil
}

// closeRoot closes the root root, when there is one.
func closeRoot(root *os.Root) error {
	if root == nil {
		return nil
	}

	return errors.Join(root.Close())
}

// openSteps makes the directory stepsDir in the root work and opens it as a
// root. A directory that exists is not an error. The path workDir only names
// the directory in an error text.
func openSteps(work *os.Root, workDir string) (*os.Root, error) {
	if err := work.Mkdir(stepsDir, launcher.ModeDir); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("make the step state directory in %q; check --work-dir: %w", workDir, err)
	}

	steps, err := work.OpenRoot(stepsDir)
	if err != nil {
		return nil, fmt.Errorf("open the step state directory in %q; check --work-dir: %w", workDir, err)
	}

	return steps, nil
}

// logAudit implements run.StepAudit: it writes each refusal of a step to the
// launcher logger.
type logAudit struct {
	log *slog.Logger
}

// RecordStepRefusal writes the claim, the step and the reason to the logger.
func (a logAudit) RecordStepRefusal(ctx context.Context, claim, step, reason string) error {
	a.log.LogAttrs(ctx, slog.LevelWarn, "step refused",
		slog.String("claim", claim), slog.String("step", step), slog.String("reason", reason))

	return nil
}

// readHandoff reads the handoff token through the handoff h. It reads a
// pipe only: the standard input for runner.HandoffStdin, and the file
// descriptor launcher.HandoffFD for runner.HandoffPipe.
func readHandoff(h runner.Handoff, log *slog.Logger) (string, launcher.ExitCode) {
	var f *os.File

	switch h {
	case runner.HandoffPipe:
		f = os.NewFile(launcher.HandoffFD, "handoff")
	case runner.HandoffStdin:
		f = os.Stdin
	case runner.HandoffKubernetes, runner.HandoffVsock:
		log.Error("this launcher release does not read the handoff", slog.String("handoff", string(h)))

		return "", launcher.ExitHandoff
	default:
		log.Error("unknown handoff")

		return "", launcher.ExitUsage
	}

	handoff, err := launcher.ReadHandoff(f)
	if err != nil {
		log.Error("read the handoff", slog.Any("error", err))

		return "", launcher.ExitHandoff
	}

	return handoff, launcher.ExitOK
}

// release returns the release that the launcher sends. A development build
// has no release, and sends 0.0.0, which a development server accepts.
func release() string {
	r, err := runner.ParseRelease(version)
	if err != nil {
		return runner.Release{Major: 0, Minor: 0, Patch: 0, Pre: ""}.String()
	}

	return r.String()
}

// removeSecrets removes the directory of the launcher in the secrets
// directory, through a root on the secrets directory.
func removeSecrets(secretsDir, made string, log *slog.Logger) {
	root, err := os.OpenRoot(secretsDir)
	if err != nil {
		log.Error("open the secrets directory", slog.Any("error", err))

		return
	}

	if err = root.RemoveAll(filepath.Base(made)); err != nil {
		log.Error("remove the directory of the launcher", slog.Any("error", err))
	}

	if err = root.Close(); err != nil {
		log.Error("close the secrets directory", slog.Any("error", err))
	}
}
