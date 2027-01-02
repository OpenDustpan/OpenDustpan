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
	"time"

	"opendustpan.org/opendustpan/internal/defaultlog"
	"opendustpan.org/opendustpan/internal/logguard"
	"opendustpan.org/opendustpan/internal/source/fileset/launcherfiles"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/helper"
	"opendustpan.org/opendustpan/pkg/launcher/procwalk"
	"opendustpan.org/opendustpan/pkg/launcher/run"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// version is the release of the build, set with -ldflags.
var version = "dev"

// helperFailed is the exit code of a helper call that failed.
const helperFailed = 1

// errWorkDirFlag reports a work directory that the launcher cannot use.
var errWorkDirFlag = errors.New("the work directory is not valid")

func main() {
	// net/http writes the bytes of an answer that it did not expect to the
	// default logger. These bytes can hold a token, also one that the launcher
	// does not know yet, so no mask can remove it.
	defaultlog.Redirect(newLogger(os.Stderr, run.NewLogMask()))

	os.Exit(int(start(os.Args, os.Stdout, os.Stderr)))
}

// start prints the usage text for a request for help, and else runs the
// launcher. The usage text needs no hardening and no environment: it reads
// nothing and starts nothing.
func start(argv []string, stdout, stderr io.Writer) launcher.ExitCode {
	if launcher.HelpRequested(argv) {
		if _, err := io.WriteString(stdout, launcher.Usage()); err != nil {
			return launcher.ExitInternal
		}

		return launcher.ExitOK
	}

	return launch(argv, stderr)
}

// newLogger answers the logger of the launcher: text on stderr, through the
// guard that escapes hidden runes, because argv and errors can hold values
// from outside. mask is below the handler, so that no record of the launcher
// goes around it: not one of the audit, and not one of another package.
func newLogger(stderr io.Writer, mask *run.LogMask) *slog.Logger {
	text := slog.NewTextHandler(mask.Writer(stderr), nil)

	return slog.New(logguard.New(text)).With(slog.String("program", launcher.Binary))
}

// launch runs one start of the binary and returns its exit code. Its
// messages go to stderr; they never hold a secret.
func launch(argv []string, stderr io.Writer) launcher.ExitCode {
	mask := run.NewLogMask()

	if err := harden(); err != nil {
		newLogger(stderr, mask).Error("protect the launcher process", slog.Any("error", err))

		return launcher.ExitSandbox
	}

	return launchMasked(argv, stderr, mask)
}

// launchMasked is launch after the protection of the process. It makes the one
// logger of the run from mask, so each mode writes through the same mask.
func launchMasked(argv []string, stderr io.Writer, mask *run.LogMask) launcher.ExitCode {
	log := newLogger(stderr, mask)

	// A helper link selects its own mode. Only the launcher can take
	// proxy or forward as a command, even when a tool passes that word.
	if len(argv) > 1 {
		switch filepath.Base(argv[0]) {
		case launcher.HelperOpenTofu, launcher.HelperGit, launcher.StepChild, launcher.SweepHelper:
			return launchMode(argv, stderr, log, mask)
		}

		switch argv[1] {
		case proxyModeName:
			return launchProxy(argv, stderr, log)
		case forwardModeName:
			return launchForward(argv, log)
		}
	}

	return launchMode(argv, stderr, log, mask)
}

// launchMode runs one mode of the command line that launcher.Parse reads.
func launchMode(argv []string, stderr io.Writer, log *slog.Logger, mask *run.LogMask) launcher.ExitCode {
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
	case launcher.ModeStepChild:
		return stepChildMode(&args, stderr)
	case launcher.ModeSweepHelper:
		return sweepHelperMode(&args, stderr)
	case launcher.ModeRun:
		return runMode(&args, log, mask)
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

// stepChildMode does one file operation of the step child. The launcher
// starts it through the name launcher.StepChild, with no environment.
func stepChildMode(args *launcher.Args, stderr io.Writer) launcher.ExitCode {
	done := make(chan int, 1)

	go func() {
		done <- stepchild.Main(args.HelperArgs, stderr, &stepchild.IO{
			Stdin: os.Stdin, Stdout: os.Stdout, Environ: os.Environ(), Sys: stepchild.Real(),
			Files: launcherfiles.Unpacker{},
		})
	}()

	// The child ends itself: the launcher has no CAP_KILL for a process of the
	// step user, so it only waits a little longer and then fails closed.
	timer := time.NewTimer(stepchild.RunLimit(args.HelperArgs))
	defer timer.Stop()

	select {
	case code := <-done:
		return launcher.ExitCode(code)
	case <-timer.C:
		return helperFailed
	}
}

// sweepHelperMode ends the processes of the step user that a step left. The
// launcher starts it through the name launcher.SweepHelper, with no
// environment. It reads only /proc.
func sweepHelperMode(args *launcher.Args, stderr io.Writer) launcher.ExitCode {
	sys, err := procwalk.RealHelperSystem()
	if err != nil {
		if _, werr := fmt.Fprintln(stderr, "dustpan-sweep-helper: "+err.Error()); werr != nil {
			return helperFailed
		}

		return helperFailed
	}

	return launcher.ExitCode(procwalk.HelperMain(args.HelperArgs, stderr, &procwalk.HelperIO{
		Environ: os.Environ(), Sys: sys,
	}))
}

// runMode runs one claimed phase.
func runMode(args *launcher.Args, log *slog.Logger, mask *run.LogMask) launcher.ExitCode {
	drop := func() error { return dropCapabilities(log) }
	if code := dropWithoutStepUser(args.StepUser, log, drop); code != launcher.ExitOK {
		return code
	}

	return runModeWith(args, log, mask, run.Run, probeIsolation)
}

// phaseFunc runs the claimed phase.
type phaseFunc func(context.Context, *run.Config) launcher.ExitCode

// probeFunc is the isolation probe of a claim.
type probeFunc func(*launcher.Args, *slog.Logger) launcher.ExitCode

// runModeWith runs one claimed phase through runPhase. A test gives its own
// runPhase to observe the call, and its own probe, so that the test does not
// depend on the environment of the process.
func runModeWith(
	args *launcher.Args, log *slog.Logger, mask *run.LogMask, runPhase phaseFunc, probe probeFunc,
) launcher.ExitCode {
	// The isolation probe of a proxied claim runs before the launcher
	// prepares anything else, so a sandbox with a route around the job proxy
	// ends before any step starts, and the claim keeps nothing of the run.
	if code := probe(args, log); code != launcher.ExitOK {
		return code
	}

	state, code := prepareStepState(args.WorkDir, log)
	if code != launcher.ExitOK {
		return code
	}

	defer func() {
		if err := state.Close(); err != nil {
			log.Error("close the step state directory", slog.Any("error", err))
		}
	}()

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

	transport, err := launcherTransport(args)
	if err != nil {
		log.Error("configure the server connection", slog.Any("error", err))

		return launcher.ExitUsage
	}

	client := &session.Client{
		Server: args.Server, Transport: transport, Release: release(), Now: nil, StepUser: stepUserOf(args),
	}

	cfg := phaseConfig(args, log, mask)
	cfg.Client, cfg.Handoff, cfg.Stop, cfg.StepState = client, handoff, stop, state

	return runPhase(context.Background(), cfg)
}

// phaseConfig returns the configuration of a phase with the values of the command
// line. Its LogMask is the mask below log, so the tokens that the run gets are
// masked in the records of each other package too.
func phaseConfig(args *launcher.Args, log *slog.Logger, mask *run.LogMask) *run.Config {
	return &run.Config{
		Client: nil, Handoff: "", WorkDir: args.WorkDir, Path: os.Getenv("PATH"), Logger: log, LogMask: mask,
		Stop: nil, Grace: nil, RenewEvery: 0, ChunkSize: 0, FlushEvery: 0, Retry: 0, Sleep: nil, Clock: nil,
		StepState: nil, Audit: logAudit{log: log},
		StepUser: args.StepUser, SecretsDir: args.SecretsDir, Capabilities: run.ReadCapabilities,
		MarkPlan: markPlan,
		FileSets: launcherfiles.Unpacker{},
	}
}

// prepareStepState opens the step state store below workDir. It returns the
// sandbox exit code when it cannot, with no step run.
func prepareStepState(workDir string, log *slog.Logger) (*run.StepStore, launcher.ExitCode) {
	state, err := newStepState(workDir)
	if err != nil {
		log.Error("prepare the step state directory; set --work-dir",
			slog.String("work_dir", workDir), slog.Any("error", err))

		return nil, launcher.ExitSandbox
	}

	return state, launcher.ExitOK
}

// newStepState opens workDir with an os root, makes the steps directory in
// it, and returns the store on that directory. The launcher never creates
// workDir.
func newStepState(workDir string) (*run.StepStore, error) {
	return newStepStateWith(workDir, closeWorkRoots)
}

// newStepStateWith is newStepState with the close of the two open roots as a
// parameter, so that a test can fail the close of the work root.
func newStepStateWith(
	workDir string, closeRoots func(work, steps io.Closer) error,
) (*run.StepStore, error) {
	if !filepath.IsAbs(workDir) {
		return nil, fmt.Errorf("%w: %q is not an absolute path; set --work-dir", errWorkDirFlag, workDir)
	}

	if filepath.Clean(workDir) == string(filepath.Separator) {
		return nil, fmt.Errorf("%w: %q is the root; set --work-dir", errWorkDirFlag, workDir)
	}

	work, err := os.OpenRoot(workDir)
	if err != nil {
		return nil, fmt.Errorf("open the work directory %q, and set --work-dir: %w", workDir, err)
	}

	if err = work.Mkdir("steps", launcher.ModeDir); err != nil && !errors.Is(err, os.ErrExist) {
		closeErr := work.Close()

		return nil, fmt.Errorf("make the steps directory in %q: %w", workDir, errors.Join(err, closeErr))
	}

	steps, err := work.OpenRoot("steps")
	if err != nil {
		return nil, fmt.Errorf("open the steps directory in %q: %w", workDir, errors.Join(err, work.Close()))
	}

	if closeErr := closeRoots(work, steps); closeErr != nil {
		return nil, fmt.Errorf("close the work directory %q: %w", workDir, closeErr)
	}

	return run.NewStepState(steps), nil
}

// closeWorkRoots closes the work root after the steps root is open. When the
// close of the work root fails, it closes the steps root too and joins the two
// errors, so that no descriptor stays open.
func closeWorkRoots(work, steps io.Closer) error {
	closeErr := work.Close()
	if closeErr == nil {
		return nil
	}

	if stepsErr := steps.Close(); stepsErr != nil {
		closeErr = errors.Join(closeErr, stepsErr)
	}

	return closeErr
}

// logAudit writes the refusal of a step to the launcher log.
type logAudit struct {
	log *slog.Logger
}

// RecordStepRefusal writes one record with the claim, the step and the
// reason.
func (a logAudit) RecordStepRefusal(ctx context.Context, claim, step, reason string) error {
	a.log.WarnContext(ctx, "refuse the step",
		slog.String("claim", claim), slog.String("step", step), slog.String("reason", reason))

	return nil
}

// RecordSweepKill writes one record with the claim, the step, the process ID
// and the comm name of a process that the sweep ended.
func (a logAudit) RecordSweepKill(ctx context.Context, claim, step string, kill run.SweepKill) error {
	a.log.InfoContext(ctx, "end a process of a step",
		slog.String("claim", claim), slog.String("step", step),
		slog.Int("pid", kill.PID), slog.String("comm", kill.Comm))

	return nil
}

// RecordSweepFailure writes one record with the claim, the step and the
// reason of a failed sweep.
func (a logAudit) RecordSweepFailure(ctx context.Context, claim, step, reason string) error {
	a.log.WarnContext(ctx, "the process sweep failed",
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

// stepUserOf returns the step user of the arguments for the session exchange,
// or nil for the user of the launcher.
func stepUserOf(args *launcher.Args) *runner.StepUser {
	if args.StepUser == nil {
		return nil
	}

	return &runner.StepUser{UID: args.StepUser.UID, GID: args.StepUser.GID}
}

func launcherTransport(args *launcher.Args) (*httpTransport, error) {
	policy, err := tlspolicy.New(args.AllowTLS12, args.TLS12Destinations)
	if err != nil {
		return nil, fmt.Errorf("--tls12-destinations: %w", err)
	}
	return newTransport(args.Server, policy)
}
