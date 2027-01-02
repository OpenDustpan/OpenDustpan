// Package run is the mode run of the launcher: it opens the job session of
// a claim, runs each step of the assignment as an argument list in its own
// process group, sends the masked log of each step, renews the claim, and
// finishes the phase. It returns the exit code of the launcher. It never
// imports a transport: the caller gives the session client.
package run

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// Config is what Run needs.
type Config struct {
	// Client sends the calls of the session.
	Client *session.Client
	// Handoff is the handoff token that the handoff gave.
	Handoff string
	// WorkDir holds the checkout, the home and the temporary directory of
	// the steps.
	WorkDir string
	// Path is the PATH of the image. A step program with a bare name is
	// found in its absolute directories only.
	Path string
	// Logger gets the messages of the launcher itself. They never hold a
	// secret or the output of a step. Nil writes none.
	Logger *slog.Logger
	// LogMask gets each token of the run. A caller that writes its log through
	// LogMask.Writer gives the same mask here. Nil takes a new one: Run then
	// masks its own records only.
	LogMask *LogMask
	// Stop closes when the platform stops the launcher, for example with
	// SIGTERM. The launcher stops the step as on a cancel and finishes the
	// phase failed.
	Stop <-chan struct{}
	// Grace returns the grace period of a step after SIGINT. Nil takes
	// runner.GraceChanges and runner.GraceOther.
	Grace func(changesResources bool) time.Duration
	// RenewEvery is the time between two renewals. Zero takes a third of
	// the lease.
	RenewEvery time.Duration
	// ChunkSize is the largest log chunk. Zero takes DefaultChunkSize.
	ChunkSize int
	// FlushEvery is the longest time that the output of a step waits
	// before it is sent. Zero takes DefaultFlushEvery.
	FlushEvery time.Duration
	// Retry is the wait before the first retry of a call that got no
	// answer. Zero takes DefaultRetry.
	Retry time.Duration
	// Sleep waits before a retry of a call and reports false when the
	// wait ended before the duration. Nil waits on the clock.
	Sleep func(ctx context.Context, d time.Duration) bool
	// Clock returns the time since a fixed moment, and also counts the time
	// that the machine was suspended. The launcher measures the lease of the
	// claim on it. Nil takes the clock of the machine.
	Clock func() (time.Duration, error)
	// StepState is the durable local state of the steps. Run refuses a nil
	// store: a step must resume after a restart.
	StepState *StepStore
	// Audit records a step that the launcher refuses. Run refuses a nil
	// audit: a refusal must leave a record.
	Audit StepAudit
	// StepUser is the user of the steps, or nil for the user of the launcher.
	StepUser *launcher.StepUser
	// SecretsDir is the memory volume directory. Run makes the step root in it.
	SecretsDir string
	// Capabilities reads the capability sets of the launcher. Run refuses a nil
	// function: the capability rule must run, with and without a step user.
	Capabilities func() (runner.CapabilitySets, error)
	// MarkPlan marks the secrets of the profiles in the readable plan. With nil, a
	// phase that got a secret of a profile stores no readable plan and fails.
	MarkPlan PlanMarker
	// FileSets checks and unpacks a file set. A nil value refuses each assignment that has
	// a file set. The step child of a launcher with a step user has its own one.
	FileSets stepchild.FileSetUnpacker
	// sweepSys holds the system calls of the sweep. A test replaces it. Nil
	// takes the system calls of the platform.
	sweepSys procSys
	// maxAssignment is set only by tests of a future protocol. Zero selects the released version.
	maxAssignment int
	// childExe is the program that starts as the step child. A test replaces it.
	// Empty takes the launcher itself.
	childExe string
	// sourceLimit is the longest time for the download and the checkout together. A test sets it.
	// Zero takes runner.SourceWait.
	sourceLimit time.Duration
	// stepRootRandom is the source of the name of the step root. A test
	// replaces it. Nil takes crypto/rand.Reader.
	stepRootRandom io.Reader
	// peerCheck reads the user of the peer of a Unix connection for the start
	// self-test. A test replaces it. Nil takes peerUID, the check of the helper.
	peerCheck func(*net.UnixConn) (uint32, error)
}

// StepAudit records a step that the launcher refuses before it starts, each
// process that a sweep ends and each failed sweep.
type StepAudit interface {
	RecordStepRefusal(ctx context.Context, claim, step, reason string) error
	// RecordSweepKill records one process that the sweep after a step ended.
	RecordSweepKill(ctx context.Context, claim, step string, kill SweepKill) error
	// RecordSweepFailure records a failed sweep or a refused start. reason is
	// one of the values of protocol.SweepFailure.
	RecordSweepFailure(ctx context.Context, claim, step, reason string) error
}

// Defaults of Config.
const (
	DefaultChunkSize  = 256 << 10
	DefaultFlushEvery = 2 * time.Second
	DefaultRetry      = time.Second
	// retries is the number of retries of a call that got no answer.
	retries = 4
	// minRenewEvery is the shortest time between two renewals.
	minRenewEvery = time.Second
	// renewParts divides the lease into the time between two renewals.
	renewParts = 3
	// versionAheadWait is the wait before a new exchange after
	// version-ahead.
	versionAheadWait = 10 * time.Second
)

// notePrefix starts each line that the launcher writes to the log of a
// step.
const notePrefix = "dustpan-launcher: "

// errWorkDir reports a work directory that the launcher cannot use.
var errWorkDir = errors.New("the work directory is not valid")

// Run runs one phase and returns the exit code of the launcher.
func Run(ctx context.Context, cfg *Config) launcher.ExitCode {
	// Defense in depth: cmd/dustpan-launcher makes both values and refuses
	// to call Run without them; this check stays so that a new caller cannot
	// run a step with no resume state or no audit record.
	if cfg == nil || cfg.StepState == nil || cfg.Audit == nil || cfg.SecretsDir == "" ||
		cfg.Capabilities == nil {
		logger(cfg).WarnContext(ctx, "the launcher has no step state, audit, capability reader or memory volume")

		return launcher.ExitSandbox
	}

	if code := checkStart(ctx, cfg); code != launcher.ExitOK {
		return code
	}

	mask := logMask(cfg)
	if code := maskHandoff(ctx, cfg, mask); code != launcher.ExitOK {
		return code
	}

	r := &phaseRun{
		cfg:     cfg,
		log:     slog.New(&maskHandler{next: logger(cfg).Handler(), mask: mask}),
		mask:    mask,
		sess:    nil,
		profile: "", variables: nil,
		profileMasks:    nil,
		masksLost:       false,
		claim:           "",
		store:           cfg.StepState,
		audit:           &maskAudit{next: cfg.Audit, mask: mask},
		mu:              sync.Mutex{},
		leaseEnds:       0,
		lease:           0,
		clock:           clockOf(cfg),
		lost:            false,
		canceled:        false,
		logStateStopped: false,
		signalErr:       nil, resourcesLeft: nil,
		renewSent: time.Time{}, beganChange: false, taken: false, endWork: nil, events: make(chan struct{}, 1),
		changed:         nil,
		phaseEnd:        time.Time{},
		checkout:        "",
		home:            "",
		tmp:             "",
		codeDir:         "",
		codeNotes:       nil,
		inputFailure:    "",
		identity:        stepIdentity{user: nil, self: launcher.Owner{UID: 0, GID: 0}, exe: childExe},
		stepRoot:        "",
		stepRootDir:     nil,
		stepDirInfo:     nil,
		stepDirPath:     "",
		helperDenials:   nil,
		gitRefusals:     nil,
		procFS:          os.DirFS("/proc"),
		sandboxErr:      nil,
		processIdent:    readProcessIdentity,
		members:         procGroupMembers,
		kill:            syscall.Kill,
		now:             time.Now,
		claimKey:        nil,
		sys:             nil,
		sweep:           processGroupSweeperValue(),
		sweepInitErr:    nil,
		sweepFailure:    protocol.SweepFailureNone,
		helperBound:     helperBound,
		start:           nil,
		startWait:       nil,
		startLimitValue: 0,
	}

	return r.runWithIdentity(ctx)
}

// maskHandoff adds the handoff token to mask. It refuses a token that the log
// cannot mask, before a call with it.
func maskHandoff(ctx context.Context, cfg *Config, mask *LogMask) launcher.ExitCode {
	if err := mask.add(cfg.Handoff); err != nil {
		logger(cfg).ErrorContext(ctx, "the handoff token is not valid", slog.Any("error", err))

		return launcher.ExitHandoff
	}

	return launcher.ExitOK
}

// checkStart refuses a memory volume directory with ":" (launcher.ExitUsage),
// and a kernel that gives no peer credentials (launcher.ExitSandbox). Both
// refusals come before the handoff and before a step.
func checkStart(ctx context.Context, cfg *Config) launcher.ExitCode {
	// ":" separates the paths of KUBECONFIG, so a path in the volume directory
	// with ":" would name two files.
	if strings.Contains(cfg.SecretsDir, ":") {
		logger(cfg).WarnContext(ctx, `--secrets-dir must not hold ":".`)

		return launcher.ExitUsage
	}

	check := cfg.peerCheck
	if check == nil {
		check = peerUID
	}

	if err := selfTestPeerCred(check); err != nil {
		logger(cfg).WarnContext(ctx, "the launcher cannot read the user ID of a socket peer.", slog.Any("error", err))

		return launcher.ExitSandbox
	}

	return launcher.ExitOK
}

// selfTestPeerCred reads the peer user of one end of a new connected Unix
// socket pair with check, and requires the user of the launcher. The helper
// refuses each connection with no peer credentials, so a kernel that gives none
// would refuse every call of a step: the launcher stops at the start instead.
// An error wraps launcher.ErrPeerCred.
func selfTestPeerCred(check func(*net.UnixConn) (uint32, error)) error {
	conns, err := unixConnPair()
	if err != nil {
		return fmt.Errorf("%w: %w", launcher.ErrPeerCred, err)
	}

	defer closeConns(conns, nil)

	got, err := check(conns[0])
	if err != nil {
		return fmt.Errorf("%w: %w", launcher.ErrPeerCred, err)
	}

	want, err := effectiveUID()
	if err != nil {
		return fmt.Errorf("%w: %w", launcher.ErrPeerCred, err)
	}

	if got != want {
		return fmt.Errorf("%w: the peer user is %d, want %d", launcher.ErrPeerCred, got, want)
	}

	return nil
}

// unixConnPair returns the two ends of a new connected Unix stream socket.
// Both descriptors close on exec.
func unixConnPair() ([2]*net.UnixConn, error) {
	var conns [2]*net.UnixConn

	syscall.ForkLock.RLock()

	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err == nil {
		syscall.CloseOnExec(fds[0])
		syscall.CloseOnExec(fds[1])
	}

	syscall.ForkLock.RUnlock()

	if err != nil {
		return conns, fmt.Errorf("make a socket pair: %w", err)
	}

	for i, fd := range fds {
		f := os.NewFile(uintptr(fd), "peer-self-test")
		c, cerr := net.FileConn(f)
		// FileConn duplicates the descriptor: close the original.
		ferr := f.Close()

		unix, ok := c.(*net.UnixConn)
		if cerr != nil || ferr != nil || !ok {
			closeConns(conns, c)

			return [2]*net.UnixConn{}, fmt.Errorf("make the connection: %w", errors.Join(cerr, ferr))
		}

		conns[i] = unix
	}

	return conns, nil
}

// closeConns closes each connection in conns and extra. A failed close of a
// connection of a refused self-test has no effect on the result.
func closeConns(conns [2]*net.UnixConn, extra net.Conn) {
	for _, c := range conns {
		if c != nil {
			if err := c.Close(); err != nil {
				continue
			}
		}
	}

	if extra != nil {
		if err := extra.Close(); err != nil {
			return
		}
	}
}

// clockOf returns the clock of cfg, or the clock of the machine.
func clockOf(cfg *Config) func() (time.Duration, error) {
	if cfg.Clock == nil {
		return bootClock
	}

	return cfg.Clock
}

// logger returns the logger of cfg, or a logger that writes nothing.
func logger(cfg *Config) *slog.Logger {
	if cfg == nil || cfg.Logger == nil {
		return slog.New(slog.DiscardHandler)
	}

	return cfg.Logger
}

// logMask returns the mask of cfg, or a new one for a caller with a plain logger.
func logMask(cfg *Config) *LogMask {
	if cfg.LogMask == nil {
		return NewLogMask()
	}

	return cfg.LogMask
}

// phaseRun is the state of one run.
type phaseRun struct {
	cfg *Config
	// log gets the messages of the launcher.
	log *slog.Logger
	// mask holds the tokens that log and audit mask.
	mask *LogMask
	sess *session.Session
	// profile is the profile of the assignment: the credentials that the
	// tool steps need, or empty when they need none.
	profile string
	// variables are the run variables of the job, or nil when it has none.
	variables *launcher.RunVariables
	// profileMasks are the secrets of the profiles that a tool step of this phase
	// got. The tool can leave them in a file, so the log of each later step hides
	// them too.
	profileMasks [][]byte
	// masksLost reports a tool step with profiles that ran before a restart of the
	// launcher. The launcher does not store its secrets.
	masksLost bool
	// claim is the key of the claim that the session runs.
	claim string
	// store keeps the durable local state of the steps.
	store *StepStore
	// audit records a step that the launcher refuses.
	audit StepAudit
	// processIdent reads the identity of a process. A test replaces it.
	processIdent func(pid int) (processIdentity, error)
	// members lists the members of a process group. A test replaces it.
	members func(pgid int) ([]int, error)
	// kill sends a signal. A test replaces it.
	kill func(pid int, sig syscall.Signal) error
	// now returns the time of the step state. A test replaces it.
	now func() time.Time
	// clock measures the lease (Config.Clock).
	clock func() (time.Duration, error)
	// sys holds the system calls of the sweep and of the wait for a step.
	sys procSys
	// sweep ends the processes that a step left. selectSweeper made it at the
	// start of Run.
	sweep sweeper
	// sweepInitErr is the error of the subreaper call on Linux. The launcher
	// refuses each step then.
	sweepInitErr error
	// sweepFailure is the reason of the failed sweep of the running step.
	sweepFailure protocol.SweepFailure
	// helperBound is the longest wait for a helper of the launcher and for the
	// step command after the group kill. A test shortens it.
	helperBound time.Duration
	// claimKey returns the key of the claim of the session. A test replaces
	// it to prove the check at use on its own.
	claimKey func() (string, error)
	// start starts the process of a step. A test replaces it.
	start func(cmd *exec.Cmd) error
	// startWait returns the channel that ends the wait for the start of a
	// step. Nil waits startLimit. A test replaces it.
	startWait func() <-chan time.Time
	// startLimitValue is the longest wait for the start of a step. Zero
	// takes startWait, the constant. A test sets it.
	startLimitValue time.Duration
	// mu guards leaseEnds, lease, lost, canceled, logStateStopped and signalErr, which
	// the renewal, the log sink and the signals set.
	mu sync.Mutex
	// leaseEnds is the time on clock at which the claim counts as lost. Each
	// accepted renewal moves it.
	leaseEnds time.Duration
	// lease is the lease that the last accepted renewal started.
	lease           time.Duration
	lost            bool
	canceled        bool
	logStateStopped bool
	// signalErr is the first signal of the running step that failed for a
	// reason other than an empty group.
	signalErr error
	// phaseEnd is the time at which the time limit of the phase ends, or the
	// zero time for no limit. runSteps sets it before the first step.
	phaseEnd time.Time
	// renewSent is the time of the last renewal. mu guards it too.
	renewSent time.Time
	// beganChange is true after the launcher asked the server to record the
	// begin of a step that changes resources. mu guards it too.
	beganChange bool
	// taken is true after the server took the finish of the phase, or ended the
	// phase itself. Only the goroutine of the phase uses it.
	taken bool
	// endWork ends the context of the steps and of the calls of the session. mu
	// guards it too.
	endWork context.CancelFunc
	// events gets a value when one of those changes.
	events chan struct{}
	// changed closes at the next change of the state. Nil when no retry waits.
	changed  chan struct{}
	checkout string
	home     string
	tmp      string
	// codeDir is the directory of the code location, relative to the checkout.
	// Empty is the top. enterCode sets it before the first step.
	codeDir string
	// codeNotes are lines about missing code of the job. The log of the first step that
	// starts gets them.
	codeNotes []string
	// inputFailure is the message of a phase whose source or run variables failed while
	// the claim was live, or empty. Only the goroutine of the phase uses it.
	inputFailure string
	// identity is the checked user of the steps. It is the one field of the
	// run that holds a user of a step.
	identity stepIdentity
	// stepRoot is the path of the step root, and stepRootDir its open handle.
	stepRoot    string
	stepRootDir *os.Root
	// stepDirInfo is the directory of the step that runs, as the launcher saw it
	// when it was new.
	stepDirInfo os.FileInfo
	// stepDirPath is the path of the directory of the step that runs, in the
	// step root, or empty between two steps.
	stepDirPath string
	// helperDenials are the denials of the helper socket of the step that
	// just ended. The steps of a phase run one after the other, so one field
	// holds them.
	helperDenials []protocol.HelperDenial
	// gitRefusals are the git requests that the helper socket of that step
	// refused for their repository.
	gitRefusals []protocol.GitRefusal
	// procFS is /proc for the check of a started process. A test replaces it.
	procFS fs.FS
	// sandboxErr is the first failure that ends the launcher with
	// launcher.ExitSandbox after the phase report.
	sandboxErr error
	// resourcesLeft is the count of the resources that a destroy left in the state,
	// or nil when the launcher did not count them. Only the goroutine of the phase uses it.
	resourcesLeft *protocol.ResourcesLeft
}

// runWithIdentity checks the step user, runs the phase and removes the step root.
func (r *phaseRun) runWithIdentity(ctx context.Context) launcher.ExitCode {
	if code := r.setupIdentity(ctx); code != launcher.ExitOK {
		return code
	}

	code := r.runAfterSetup(ctx)
	if rootCode := r.closeStepRoot(ctx); code == launcher.ExitOK {
		code = rootCode
	}

	return code
}

// runAfterSetup is the rest of Run, after the check of the step user and the
// step root. The caller removes the step root.
func (r *phaseRun) runAfterSetup(ctx context.Context) launcher.ExitCode {
	if err := r.prepareDirs(); err != nil {
		r.log.WarnContext(ctx, "prepare the work directory", slog.Any("error", err))

		return launcher.ExitSandbox
	}

	if err := r.selectCleanup(ctx); err != nil {
		r.log.WarnContext(ctx, "select the cleanup mode", slog.Any("error", err))

		return launcher.ExitSandbox
	}

	sess, code := r.open(ctx)
	if sess == nil {
		return code
	}

	r.sess = sess
	r.profile = sess.Assignment.Profile
	r.claim = sess.Assignment.Job + "/" + sess.Assignment.Phase
	r.claimKey = sess.ClaimKey

	// The token owns the claim that the open exchange named. A claim that
	// does not pass the check at open stops the launcher before a step. The
	// assignment names no step yet, so the audit record names the claim
	// only.
	if err := r.authorizeClaimAtUse(r.claim); err != nil {
		r.markLost()
		r.logRefusal(ctx, r.refuse(ctx, "", claimLostReason))
		r.log.WarnContext(ctx, "the claim of the session is not valid", slog.Any("error", err))

		return launcher.ExitClaimLost
	}

	return r.runPhase(ctx)
}

// prepareDirs creates the checkout, the home and the temporary directory of
// the steps in the work directory, with mode launcher.ModeDir.
func (r *phaseRun) prepareDirs() error {
	if !filepath.IsAbs(r.cfg.WorkDir) {
		return fmt.Errorf("%w: the work directory %q is not an absolute path; set --work-dir",
			launcher.ErrUsage, r.cfg.WorkDir)
	}

	// Defense in depth: cmd/dustpan-launcher/newStepState refuses the same
	// work directory before it calls Run; this check stays so that a caller
	// of Run cannot make the checkout, the home and the temporary directory
	// under the root.
	if filepath.Clean(r.cfg.WorkDir) == string(filepath.Separator) {
		return fmt.Errorf("%w: the work directory %q is the root; set --work-dir",
			launcher.ErrUsage, r.cfg.WorkDir)
	}

	info, err := os.Stat(r.cfg.WorkDir)
	if err != nil {
		return fmt.Errorf("open the work directory %q, and set --work-dir: %w", r.cfg.WorkDir, err)
	}

	// Defense in depth: the work directory must exist and be a directory
	// before the launcher makes the three directories below it; this check
	// stays so that a file that the flag names cannot become a checkout.
	if !info.IsDir() {
		return fmt.Errorf("%w: %q is not a directory; set --work-dir", errWorkDir, r.cfg.WorkDir)
	}

	r.checkout = filepath.Join(r.cfg.WorkDir, "checkout")
	r.home = filepath.Join(r.cfg.WorkDir, "home")
	r.tmp = filepath.Join(r.cfg.WorkDir, "tmp")

	if r.identity.hasStepUser() {
		return r.prepareStepUserDirs()
	}

	for _, dir := range []string{r.checkout, r.home, r.tmp} {
		if err := os.MkdirAll(dir, launcher.ModeDir); err != nil {
			return fmt.Errorf("create %s: %w", filepath.Base(dir), err)
		}

		// A step of an earlier launcher on this work directory can leave a link, and
		// the files would then go to its target.
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
			return fmt.Errorf("%w: %s is not a directory: delete it", errWorkDir, filepath.Base(dir))
		}

		if err := os.Chmod(dir, launcher.ModeDir); err != nil {
			return fmt.Errorf("set the mode of %s: %w", filepath.Base(dir), err)
		}
	}

	return nil
}

// prepareStepUserDirs makes the checkout, the home and the temporary directory
// through the step child, so that the step user owns them. A directory that
// exists is refused.
func (r *phaseRun) prepareStepUserDirs() error {
	root, err := os.OpenRoot(r.cfg.WorkDir)
	if err != nil {
		return fmt.Errorf("open the work directory: %w", err)
	}

	for _, name := range []string{"checkout", "home", "tmp"} {
		if err = r.identity.mkdir(root, name); err != nil {
			return errors.Join(err, root.Close())
		}
	}

	if err = root.Close(); err != nil {
		return fmt.Errorf("close the work directory: %w", err)
	}

	return nil
}

// open exchanges the handoff token for a job session. On version-ahead it
// tries again until runner.VersionAheadLimit. It returns a nil session and
// the exit code when it fails.
func (r *phaseRun) open(ctx context.Context) (*session.Session, launcher.ExitCode) {
	if !launcher.ValidHandoffToken(r.cfg.Handoff) {
		r.log.WarnContext(ctx, "the handoff token is not valid")

		return nil, launcher.ExitHandoff
	}

	var since time.Time

	for {
		sess, err := session.Open(ctx, r.cfg.Client, r.cfg.Handoff)

		switch {
		case err == nil:
			return sess, launcher.ExitOK
		case errors.Is(err, session.ErrVersionAhead):
			if since.IsZero() {
				since = time.Now()
			}

			if runner.CheckVersionAhead(since, time.Now()) != nil {
				r.log.WarnContext(ctx, "the server stayed older than this release", slog.Any("error", err))

				return nil, launcher.ExitVersion
			}

			if !sleep(ctx, r.cfg.Stop, versionAheadWait) {
				return nil, launcher.ExitHandoff
			}
		case errors.Is(err, protocol.ErrDisplay):
			return nil, launcher.ExitUsage
		case errors.Is(err, session.ErrClaimLost):
			r.log.WarnContext(ctx, "the claim of the session is lost", slog.Any("error", err))

			return nil, launcher.ExitClaimLost
		case errors.Is(err, session.ErrVersionUnsupported):
			r.log.WarnContext(ctx, "the server refused the release of the launcher", slog.Any("error", err))

			return nil, launcher.ExitVersion
		default:
			r.log.WarnContext(ctx, "open the job session", slog.Any("error", err))

			return nil, launcher.ExitHandoff
		}
	}
}

// sleep waits for d. It returns false when ctx ends or stop closes first.
func sleep(ctx context.Context, stop <-chan struct{}, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()

	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	case <-stop:
		return false
	}
}

// runPhase checks the assignment, runs the steps under the renewal and
// finishes the phase.
func (r *phaseRun) runPhase(ctx context.Context) launcher.ExitCode {
	a := &r.sess.Assignment

	if a.Sweep != "" {
		r.log.WarnContext(ctx, "this launcher release does not run a sweep")

		return launcher.ExitInternal
	}

	if reason, code := r.cfg.unsupported(r.sess.AssignmentVersion, a); reason != "" {
		r.log.WarnContext(ctx, "the launcher cannot run the assignment", slog.String("reason", reason))

		return r.finish(
			ctx,
			protocol.Finish{
				Succeeded:     false,
				Message:       reason,
				ResourcesLeft: nil,
				LeaseLost:     false,
				UnstoredState: nil,
			},
			code,
		)
	}

	r.endLeftSteps(ctx)

	if code, ok := r.startLease(ctx); !ok {
		if r.isLost() {
			return r.endLost(ctx)
		}

		return code
	}

	// The end of the claim ends each call that still waits for the server. The
	// function is set before the loops start, because each of them can end the
	// claim.
	work, endWork := context.WithCancel(ctx)
	defer endWork()

	r.set(func() { r.endWork = endWork })

	renewCtx, stopRenew := context.WithCancel(ctx)

	var loops sync.WaitGroup

	loops.Go(func() { r.renewLoop(renewCtx) })
	loops.Go(func() { r.watchLease(renewCtx) })

	outcome, failed := r.runWork(work)

	// The renewal loop runs until the report ends, so that the retries of the
	// report, which can wait up to a lease each, keep the claim.
	code := launcher.ExitClaimLost
	if !r.isLost() {
		code = r.finishSteps(ctx, work, outcome, failed)
	}

	stopRenew()
	loops.Wait()

	// A renewal that the server refuses because it already took the finish also
	// marks the claim as lost. The server has the outcome then, and gets no
	// second one.
	if r.isLost() && !r.taken {
		return r.endLost(ctx)
	}

	if code == launcher.ExitOK && r.sandboxFailed() {
		return launcher.ExitSandbox
	}

	return code
}

// unsupported returns the reason why this release cannot run the
// assignment a of version v, and the exit code after the report, or "".
func (c *Config) unsupported(v int, a *protocol.Assignment) (string, launcher.ExitCode) {
	limit := c.maxAssignment
	if limit == 0 {
		limit = runner.AssignmentVersion
	}

	switch {
	case v > limit:
		return fmt.Sprintf("the assignment has the version %d, and this launcher release reads up to %d",
			v, limit), launcher.ExitOK
	case !knownPhase(job.PhaseKind(a.Phase)):
		// Defense in depth: the server knows the kind of each phase; this check stays so
		// that a phase of another release, which could change resources, passes none of
		// the checks below.
		return "this launcher release does not know the kind of the phase", launcher.ExitOK
	case len(a.Steps) == 0:
		return "the assignment has no step", launcher.ExitOK
	case a.TimeLimit < 0 || a.TimeLimit > protocol.FromStd(job.MaxPhaseTimeout):
		// Defense in depth: the server bounds the limit when it stores the job. This check
		// stays so that a value that this release cannot count never reads as no limit. It
		// compares the wire value, because the conversion of a large one can overflow.
		return "the time limit of the phase is not valid", launcher.ExitOK
	default:
		return unsupportedInput(v, a, c.FileSets)
	}
}

// unsupportedInput is unsupported for the code, the files and the variables of a.
func unsupportedInput(v int, a *protocol.Assignment, files stepchild.FileSetUnpacker) (string, launcher.ExitCode) {
	variables := unsupportedVariables(a)

	switch {
	case a.Source != nil && a.FileSet != nil:
		return "the assignment has a source snapshot and a file set", launcher.ExitSource
	case variables != "":
		return variables, launcher.ExitOK
	// Defense in depth: the claim checks the operation version. Check the
	// assignment itself too, so a wrong version cannot start a step.
	case a.FileSet != nil && v < runner.FileSetAssignmentVersion:
		return fmt.Sprintf("assignment version %d cannot have a file set", v), launcher.ExitSource
	case a.Variables && v < runner.FileSetAssignmentVersion:
		return fmt.Sprintf("assignment version %d cannot have run variables", v), launcher.ExitOK
	default:
		return unsupportedFiles(a, files)
	}
}

// unsupportedFiles checks the unpacker and phase independently of the version.
func unsupportedFiles(a *protocol.Assignment, files stepchild.FileSetUnpacker) (string, launcher.ExitCode) {
	switch {
	case a.FileSet != nil && files == nil:
		return "this launcher cannot unpack a file set", launcher.ExitSource
	case a.FileSet != nil && a.Phase != string(job.PhasePlan):
		// Defense in depth: the server starts no apply for uploaded files; this check stays
		// so that a server with a fault cannot start a change with them.
		return "the assignment has a file set outside a plan phase", launcher.ExitSource
	default:
		return unsupportedSource(a)
	}
}

func unsupportedSource(a *protocol.Assignment) (string, launcher.ExitCode) {
	switch {
	case a.Source == nil && job.PhaseKind(a.Phase).Changes():
		// Defense in depth: the server refuses such a job before a runner claims it; this
		// check stays so that a server with a fault cannot start a change with no code.
		return "the phase changes resources, and the assignment has no source", launcher.ExitSource
	case a.Source != nil && len(a.Source.Submodules)+len(a.Source.LargeFiles) != 0:
		return "this launcher release cannot download a submodule or a large file", launcher.ExitSource
	default:
		return "", launcher.ExitOK
	}
}

// unsupportedVariables is unsupported for the run variables of a.
func unsupportedVariables(a *protocol.Assignment) string {
	switch {
	case !a.Variables:
		return ""
	case a.Phase != string(job.PhasePlan):
		return "the assignment has run variables outside a plan phase"
	case !slices.ContainsFunc(a.Steps, func(s protocol.Step) bool { return takesVariables(a, &s) }):
		// The values would have no effect, and nothing would say so.
		return "the assignment has run variables and no step that runs tofu plan"
	default:
		return ""
	}
}

// knownPhase reports whether this release knows the kind k.
func knownPhase(k job.PhaseKind) bool {
	switch k {
	case job.PhasePlan, job.PhaseApply, job.PhaseDeliver:
		return true
	default:
		return false
	}
}

// finish ends the phase with f. It returns code when the server has the
// outcome, launcher.ExitClaimLost when the claim is lost, and
// launcher.ExitUnreported when the report failed.
func (r *phaseRun) finish(ctx context.Context, f protocol.Finish, code launcher.ExitCode) launcher.ExitCode {
	return r.finished(ctx, r.retryReport(ctx, func() error { return r.sess.Finish(ctx, f) }), code)
}

// finishSteps is finish for the outcome of the steps, while the renewal runs.
// Without the result of a change, nobody knows if the change was complete. So
// the launcher goes on while it holds the claim, for at most lateResultFor.
//
// waits ends with the claim, and ends only the waits. A call that is on its way
// goes on until its answer or its time limit: the server can have taken it, and
// must not get a second result. code is the exit code after the report.
func (r *phaseRun) finishSteps(
	ctx, waits context.Context, f protocol.Finish, code launcher.ExitCode,
) launcher.ExitCode {
	err := r.retryWithin(waits, func() error { return r.tryFinish(ctx, f) })
	if lateRetry(err) && !r.isLost() && r.changeBegan() {
		err = r.keepTrying(ctx, waits, f)
	}

	return r.finished(ctx, err, code)
}

// finished returns the exit code of a finish that ended with err, and code when
// the server took it.
func (r *phaseRun) finished(ctx context.Context, err error, code launcher.ExitCode) launcher.ExitCode {
	switch {
	case err == nil:
		r.taken = true

		return code
	case errors.Is(err, session.ErrClaimLost):
		r.log.WarnContext(ctx, "finish the phase: the claim is lost")

		return launcher.ExitClaimLost
	default:
		r.log.WarnContext(ctx, "finish the phase", slog.Any("error", err))

		return launcher.ExitUnreported
	}
}

// retry calls call, and calls it again after a wait when it got no answer,
// up to retries times. A Retry-After of the answer that is longer than the
// wait raises the wait, up to runner.MinLease: the shortest claim lease, so
// one wait never outlasts a lease. The backoff of the next wait is unchanged.
//
// It is for a call that the end of the work makes useless: a call before the
// process of a step, or the upload of a plan. A lost claim, a cancel and a stop
// signal end the wait at once.
func (r *phaseRun) retry(ctx context.Context, call func() error) error {
	return r.retryUntil(ctx, r.cfg.Stop, r.endReason, call)
}

// retryReport is retry for a report: a part of a log, the end of a step or the
// end of the phase. Only a lost claim ends its wait, because the server also
// needs the reports of a job that a cancel or a stop signal ended.
func (r *phaseRun) retryReport(ctx context.Context, call func() error) error {
	return r.retryUntil(ctx, nil, r.lostReason, call)
}

// retryWithin is retry with a context that ends only the waits: a call that
// runs goes on until it has its answer.
func (r *phaseRun) retryWithin(waits context.Context, call func() error) error {
	return r.retryUntil(waits, nil, r.lostReason, call)
}

// retryUntil is retry with a wait that ends at once when reason gives a text.
// It asks reason after each change of the state and when stop closes. The
// error then holds that text and the last error of call.
func (r *phaseRun) retryUntil(
	ctx context.Context, stop <-chan struct{}, reason func() string, call func() error,
) error {
	wait := r.cfg.Retry
	if wait <= 0 {
		wait = DefaultRetry
	}

	err := call()

	for i := 0; i < retries && errors.Is(err, session.ErrUnavailable); i++ {
		d := wait

		var serr *session.Error
		// Defense in depth: the transport caps the header too; this cap
		// stays so that another transport cannot stall a lease.
		if errors.As(err, &serr) && serr.RetryAfter > d {
			d = min(serr.RetryAfter, runner.MinLease)
		}

		if !r.waitRetry(ctx, d, stop, reason) {
			if why := reason(); why != "" {
				return fmt.Errorf("%s: %w", why, err)
			}

			return err
		}

		wait *= 2
		err = call()
	}

	return err
}

// waitRetry waits for d. It returns false at once when ctx ends, and when
// reason gives a text before or during the wait.
func (r *phaseRun) waitRetry(ctx context.Context, d time.Duration, stop <-chan struct{}, reason func() string) bool {
	if reason() != "" {
		return false
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	go func() {
		defer cancel()

		// Take the channel before the check, so that no change is missed.
		for changed := r.nextChange(); reason() == ""; changed = r.nextChange() {
			select {
			case <-changed:
			case <-stop:
				return
			case <-ctx.Done():
				return
			}
		}
	}()

	return r.sleep(ctx, d)
}

// lostReason returns why the launcher reports nothing more, except the result
// of a phase that changes resources, or "".
func (r *phaseRun) lostReason() string {
	if r.isLost() {
		return claimLostReason
	}

	return ""
}

// sleep waits for d before a retry. The Sleep of the config replaces the
// wait of the clock.
func (r *phaseRun) sleep(ctx context.Context, d time.Duration) bool {
	if r.cfg.Sleep != nil {
		return r.cfg.Sleep(ctx, d)
	}

	return sleep(ctx, nil, d)
}

// renewLoop renews the claim until ctx ends. It records a cancel and a lost
// claim, and signals each change on events.
func (r *phaseRun) renewLoop(ctx context.Context) {
	t := time.NewTimer(r.renewAfter(nil))
	defer t.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}

		err := r.renewClaim(ctx)
		if r.isLost() {
			return
		}

		if err != nil && ctx.Err() == nil {
			r.log.WarnContext(ctx, "renew the claim", slog.Any("error", err))
		}

		t.Reset(r.renewAfter(err))
	}
}

// set changes the state under the lock, and signals events and each wait of a
// retry.
func (r *phaseRun) set(change func()) {
	r.mu.Lock()
	change()

	if r.changed != nil {
		close(r.changed)
		r.changed = nil
	}

	r.mu.Unlock()

	select {
	case r.events <- struct{}{}:
	default:
	}
}

// nextChange returns a channel that closes at the next change of the state.
// Unlike events, it wakes each reader.
func (r *phaseRun) nextChange() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.changed == nil {
		r.changed = make(chan struct{})
	}

	return r.changed
}

// markLost records that the claim is lost.
func (r *phaseRun) markLost() {
	r.set(func() {
		r.lost = true

		if r.endWork != nil {
			r.endWork()
		}
	})
}

// isLost reports whether the claim is lost.
func (r *phaseRun) isLost() bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.lost
}

// isCanceled reports whether a cancel stops the work.
func (r *phaseRun) isCanceled() bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.canceled
}

// markLogStateStopped records that the launcher cannot store the next log
// sequence of a step, so the step ends now.
func (r *phaseRun) markLogStateStopped() {
	r.set(func() { r.logStateStopped = true })
}

// isLogStateStopped reports whether the launcher ends a step because it
// cannot store the next log sequence.
func (r *phaseRun) isLogStateStopped() bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.logStateStopped
}

// runSteps runs each step in order and returns the outcome of the phase.
func (r *phaseRun) runSteps(ctx context.Context) protocol.Finish {
	// The limit counts from here, for this claim of the phase. A launcher that starts again
	// cannot give the claim a new limit: the server takes the handoff token one time, so it
	// opens no second session. A later claim after a lost one runs each step again, and it
	// has a limit of its own.
	limit := r.sess.Assignment.TimeLimit.Std()
	if limit > 0 {
		r.phaseEnd = time.Now().Add(limit)
	}

	var unstored *protocol.UnstoredState

	for i := range r.sess.Assignment.Steps {
		step := &r.sess.Assignment.Steps[i]

		// A step that starts after the limit would get SIGINT at once, and a
		// tool that changes resources must not start only to be stopped. A lost
		// claim, a cancel or a stop signal goes before the limit as the reason:
		// runStep refuses the step for it.
		if r.phaseEnded() && r.endReason() == "" {
			r.refuseUnstarted(ctx, step, phaseLimitReason(limit))

			return protocol.Finish{
				Succeeded: false, Message: fmt.Sprintf("step %s: %s", step.Name, phaseLimitReason(limit)),
				ResourcesLeft: nil, LeaseLost: false, UnstoredState: unstored,
			}
		}

		if err := r.beginStepDir(i); err != nil {
			return r.sandboxFinish(ctx, step.Name, err)
		}

		res := r.runStep(ctx, step)
		if res.unstored != nil {
			unstored = res.unstored
		}

		// A failed removal counts also after a failed step: the directory can
		// still hold the files of the step.
		if err := r.endStepDir(i); err != nil {
			return r.removeFailed(ctx, i, err)
		}

		if finish, done := r.stepFinish(step.Name, step.AllowFailure, res, unstored); done {
			return finish
		}
	}

	return protocol.Finish{
		Succeeded: true, Message: "", ResourcesLeft: r.resourcesLeft, LeaseLost: false, UnstoredState: nil,
	}
}

func (r *phaseRun) stepFinish(
	stepName string, allowFailure bool, res stepResult, unstored *protocol.UnstoredState,
) (protocol.Finish, bool) {
	switch {
	case r.isLost():
		return protocol.Finish{
			Succeeded: false, Message: "the claim is lost", ResourcesLeft: nil, LeaseLost: false,
			UnstoredState: unstored,
		}, true
	case res.reason != "":
		return protocol.Finish{
			Succeeded: false, Message: fmt.Sprintf("step %s: %s", stepName, res.reason),
			ResourcesLeft: nil, LeaseLost: false, UnstoredState: unstored,
		}, true
	case res.exitCode != 0 && !allowFailure:
		return protocol.Finish{
			Succeeded: false, Message: fmt.Sprintf("step %s ended with the exit code %d", stepName, res.exitCode),
			ResourcesLeft: nil, LeaseLost: false, UnstoredState: unstored,
		}, true
	case res.unstored != nil:
		return protocol.Finish{
			Succeeded: false, Message: fmt.Sprintf("step %s: %s", stepName, recoveryFinishReason(res.unstored)),
			ResourcesLeft: nil, LeaseLost: false, UnstoredState: unstored,
		}, true
	default:
		var none protocol.Finish

		return none, false
	}
}

// phaseEnded reports whether the time limit of the phase ended. A phase with no limit has no
// end.
func (r *phaseRun) phaseEnded() bool {
	return !r.phaseEnd.IsZero() && !time.Now().Before(r.phaseEnd)
}

// phaseLimitReason is the reason of a step that the time limit of its phase stopped, or
// that did not start because of it.
func phaseLimitReason(limit time.Duration) string {
	return fmt.Sprintf("the phase did not end in its time limit of %v", limit)
}

// sandboxFinish fails the phase for a failure of the sandbox of a step: the
// directory of the step. The launcher ends with launcher.ExitSandbox after the
// report.
func (r *phaseRun) sandboxFinish(ctx context.Context, step string, err error) protocol.Finish {
	r.log.WarnContext(ctx, "the sandbox of a step failed", slog.String("step", step), slog.Any("error", err))
	r.setSandboxErr(err)

	return protocol.Finish{
		Succeeded:     false,
		Message:       fmt.Sprintf("step %s: %s", step, sandboxReason(err)),
		ResourcesLeft: nil,
		LeaseLost:     false,
		UnstoredState: nil,
	}
}

// removeFailed fails the phase after the directory of the step with the index
// i could not be removed. No later step starts: the next step, when one
// exists, gets a step end with exit code -1 and the reason. The launcher ends
// with launcher.ExitSandbox after the report.
func (r *phaseRun) removeFailed(ctx context.Context, i int, err error) protocol.Finish {
	steps := r.sess.Assignment.Steps
	finish := r.sandboxFinish(ctx, steps[i].Name, err)

	if i+1 >= len(steps) || r.isLost() {
		return finish
	}

	next := &steps[i+1]
	reason := fmt.Sprintf("the directory of the previous step could not be removed: %s.",
		r.sandboxDetail(err, ErrStepDirRemove))
	r.refuseUnstarted(ctx, next, reason)

	return protocol.Finish{
		Succeeded:     false,
		Message:       fmt.Sprintf("step %s: %s", next.Name, sandboxReason(err)),
		ResourcesLeft: nil,
		LeaseLost:     false,
		UnstoredState: nil,
	}
}

// sandboxReason returns the text of a failure of the sandbox that the server
// keeps: the sentinel only, with no path.
func sandboxReason(err error) string {
	for _, s := range []error{ErrStepOwner, ErrStepDirRemove, ErrStepSignal, ErrStepCredential, ErrStepUserWorkDir} {
		if errors.Is(err, s) {
			return s.Error()
		}
	}

	return "the sandbox of the step failed"
}

// setSandboxErr keeps the first failure of the sandbox.
func (r *phaseRun) setSandboxErr(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.sandboxErr == nil {
		r.sandboxErr = err
	}
}

// sandboxFailed reports whether a failure of the sandbox was kept.
func (r *phaseRun) sandboxFailed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.sandboxErr != nil
}

// selectCleanup opens the system calls of the sweep, selects the cleanup mode
// one time and writes it to the log of the launcher. A failed subreaper call
// on Linux does not stop the launcher here: it refuses each step, and the step
// end carries the reason.
func (r *phaseRun) selectCleanup(ctx context.Context) error {
	sys := r.cfg.sweepSys

	if sys == nil {
		def, err := defaultSweepSys()
		if err != nil {
			return err
		}

		sys = def
	}

	r.sys = sys

	sw, err := selectSweeper(sys, time.Now)
	if err != nil {
		r.sweepInitErr = err
	}

	// A separate step user gets the sweep helper: the launcher has no
	// CAP_KILL for a process of that user. With no step user, no helper starts.
	if h := newHelperRunner(r.identity, sys); h != nil && sw.setHelper != nil {
		sw.setHelper(h)
	}

	r.sweep = sw
	r.log.InfoContext(
		ctx,
		"cleanup mode",
		slog.String("mode", string(sw.mode)),
		slog.String("note", cleanupLine(sw.mode)),
	)

	return nil
}

// cleanupLine is the line that names the cleanup mode, in the log of the
// launcher at its start and in the log of each step.
func cleanupLine(mode protocol.CleanupMode) string {
	switch mode {
	case protocol.CleanupPID1:
		return "cleanup mode pid1: the launcher ends every process of its namespace after each step."
	case protocol.CleanupSubreaper:
		return "cleanup mode subreaper: a process of a step can stay after a crash of the launcher."
	case protocol.CleanupProcessGroup:
		return "cleanup mode process-group: a process that leaves the process group of the step can stay."
	default:
		return "cleanup mode unknown."
	}
}

// processGroupSweeperValue is the sweeper of a phaseRun before Run selects
// one.
func processGroupSweeperValue() sweeper {
	return sweeper{mode: protocol.CleanupProcessGroup, sweep: processGroupSweep, setHelper: nil}
}
