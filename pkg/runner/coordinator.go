package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"slices"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
)

// Work is one claimed phase or sweep, as a coordinator sees it. It holds
// no secret: the launcher gets the credentials through its job session.
// It has the fields of protocol.Work.
type Work struct {
	// Operation and Token name the durable claim.
	Operation string
	Token     int64
	ExpiresAt time.Time
	// Lease is the lease of the pool. The holder renews after RenewEvery.
	Lease time.Duration
	// Job and Phase name a claimed phase. Both are empty for a sweep.
	Job   job.ID
	Phase int
	// Sweep is the ID of a claimed sweep, or empty for a phase.
	Sweep string
	// Image is the image of the steps, from the settings of the unit or of
	// the sweep target, or empty for the default image of the runner.
	Image string
	// ServiceAccount is the Kubernetes service account of the unit, or
	// empty for the default of the coordinator. It is always empty for a
	// sweep: the coordinator of a pool for sweeps uses its own read-only
	// service account (ServiceAccountFor).
	ServiceAccount string
	// UntrustedPreview is true for a preview of an untrusted ref. Such a
	// claim runs only as a service account in ServiceAccounts.Previews, and
	// never as ServiceAccounts.Default (ServiceAccountForOperation).
	UntrustedPreview bool
	// Deadline is the longest time that the launcher may run: the sum of
	// the timeouts of the steps or the timeout of the sweep, plus the grace
	// periods and the allowances (LimitsFor).
	Deadline time.Duration
	// Grace is the time from the first signal of a cancel to the end of
	// the launcher (LimitsFor).
	Grace time.Duration
}

// ServiceAccounts are the service accounts that the Helm values of a
// Kubernetes coordinator name.
type ServiceAccounts struct {
	// Own is the service account of the coordinator. No Job runs as it,
	// because it can create Jobs and read pods.
	Own string
	// Sweep is the read-only service account of every Job of a pool for
	// sweeps.
	Sweep string
	// Default is the service account of a Job of a pool for jobs whose
	// unit names none. It must be in Allowed.
	Default string
	// Allowed lists the service accounts that a Job of a pool for jobs may
	// run as.
	Allowed []string
	// Previews lists the service accounts that carry the flag "allowed for
	// untrusted previews". Each one must also be in Allowed.
	Previews []string
}

// ServiceAccountFor returns the service account of the Job of w for a
// coordinator of a pool with the purpose p and the settings sa:
//   - For PurposeSweeps, sa.Sweep. A Work of a sweep that names a service
//     account fails.
//   - For PurposeJobs, w.ServiceAccount, or sa.Default when it is empty,
//     only when sa.Allowed lists it.
//
// It returns ErrInvalid for a service account that is empty, that
// sa.Allowed does not list, or that is sa.Own. The coordinator then starts
// no Job and releases the claim with the reason.
func ServiceAccountFor(p Purpose, w *Work, sa *ServiceAccounts) (string, error) {
	var name string

	switch p {
	case PurposeSweeps:
		if w.ServiceAccount != "" {
			return "", fmt.Errorf("%w: the work of a sweep names a service account", ErrInvalid)
		}

		name = sa.Sweep
	case PurposeJobs:
		name = w.ServiceAccount
		if name == "" {
			name = sa.Default
		}

		if !slices.Contains(sa.Allowed, name) {
			return "", fmt.Errorf("%w: service account %q is not in the allowlist of the coordinator", ErrInvalid, name)
		}
	default:
		return "", fmt.Errorf("%w: unknown purpose %q", ErrInvalid, p)
	}

	if name == "" || name == sa.Own {
		return "", fmt.Errorf("%w: a Job never runs as the service account of the coordinator, or as none", ErrInvalid)
	}

	return name, nil
}

// ErrPreviewIdentity reports an untrusted preview with no service account, or
// with a service account that ServiceAccounts.Previews does not list. It wraps
// ErrInvalid.
var ErrPreviewIdentity = fmt.Errorf("%w: the identity is not allowed for an untrusted preview", ErrInvalid)

// ServiceAccountForOperation returns the service account of the pod of an
// operation. For a claim that is not an untrusted preview, it returns
// ServiceAccountFor. For an untrusted preview, it returns w.ServiceAccount only
// when sa.Previews lists it and ServiceAccountFor accepts it. It never uses
// sa.Default for an untrusted preview: an empty w.ServiceAccount returns
// ErrPreviewIdentity, and the coordinator starts no Job.
func ServiceAccountForOperation(p Purpose, w *Work, sa *ServiceAccounts) (string, error) {
	if w == nil || sa == nil {
		return "", fmt.Errorf("%w: no work or no service accounts", ErrInvalid)
	}

	if !w.UntrustedPreview {
		return ServiceAccountFor(p, w, sa)
	}

	if w.ServiceAccount == "" {
		return "", fmt.Errorf("%w: the preview names no service account, and the default is never used",
			ErrPreviewIdentity)
	}

	if !slices.Contains(sa.Previews, w.ServiceAccount) {
		return "", fmt.Errorf("%w: service account %q", ErrPreviewIdentity, w.ServiceAccount)
	}

	return ServiceAccountFor(p, w, sa)
}

// The time from a claim to the job session. A Job or a sandbox can wait
// for a node, an image pull or the source before its launcher opens a
// session. The runner renews the claim until then, for MaxSessionWait at
// most.
const (
	// MaxSessionWait is the longest time from the claim time of a claim
	// (SessionStore) to the job session of its launcher. After it,
	// SessionStore.OpenSession refuses the session, and
	// SessionStore.RunnerRenew fails with ErrSessionWaitPassed and changes
	// nothing. The caller then releases the claim through job.Claimer or
	// SweepClaimer.
	MaxSessionWait = 30 * time.Minute
	// SourceWait is the longest time that the launcher waits for a source
	// snapshot that is not ready.
	SourceWait = 10 * time.Minute
	// StartAllowance is the fixed part of the deadline of a Job or a
	// sandbox for the time before the first step: the schedule, the image
	// pull, the session and the source.
	StartAllowance = MaxSessionWait + SourceWait
)

// CheckRunnerRenew checks a renewal by the runner of a claim with the
// claim time claimedAt. It returns ErrSessionOpen when the launcher of the
// claim opened its session, also after MaxSessionWait: the runner then
// stops its renewals and leaves the Job or the sandbox alone. It returns
// ErrClaimLost after MaxSessionWait with no session. The store changes
// nothing then: the caller releases the claim through job.Claimer or
// SweepClaimer (SessionStore.RunnerRenew).
func CheckRunnerRenew(claimedAt time.Time, sessionOpen bool, now time.Time) error {
	switch {
	case sessionOpen:
		return ErrSessionOpen
	case now.Sub(claimedAt) > MaxSessionWait:
		return fmt.Errorf("%w: no job session %v after the claim", ErrClaimLost, MaxSessionWait)
	default:
		return nil
	}
}

// Grace periods of a step after a cancel or a timeout: SIGINT first, then
// SIGKILL after the grace period. The tools stop at a safe point on SIGINT
// and save their state.
const (
	// GraceChanges is the grace period of a step that changes resources.
	GraceChanges = 10 * time.Minute
	// GraceOther is the grace period of any other step.
	GraceOther = 10 * time.Second
	// ReportTime is the time that the launcher has after the last step to
	// upload its last log chunks and finish.
	ReportTime = 2 * time.Minute
)

// GraceFor returns the grace period of s.
func GraceFor(s *job.Step) time.Duration {
	if s.ChangesResources {
		return GraceChanges
	}

	return GraceOther
}

// SessionCancelBound is the longest time from a requested cancel to the
// last renewal of the claim of a job session: the longest grace period of a
// step (GraceChanges) and the time for the last log chunks and the finish
// (ReportTime). SessionStore.SessionRenew refuses a renewal after it, so a
// launcher that ignores a cancel loses its claim, and the operation ends
// canceled.
const SessionCancelBound = GraceChanges + ReportTime

// SessionCancelSkew is the longest time that the time of a cancel may be later
// than the time of a renewal. For a renewal, both times come from the clock of the
// database. The check of a job token takes now from the clock of the server.
// One minute is far over such a gap and far under SessionCancelBound. A cancel
// later than now plus this time is not a valid time of a cancel, and a renewal
// of it is refused.
const SessionCancelSkew = time.Minute

// SessionCancel is the cancel state of the operation of a job session, as the
// store holds it. Requested is true when a cancel is requested. At is the time
// of the cancel on the clock of the store: the zero Time when the store holds
// no time for the cancel.
type SessionCancel struct {
	Requested bool
	At        time.Time
}

// CheckSessionRenew checks a renewal of the claim of a job session at now. It
// returns nil when no cancel is requested. It returns ErrClaimLost when the cancel is older than
// SessionCancelBound, and also when a cancel is requested but its time is the
// zero Time: a cancel with no time is not a young cancel. A renewal at exactly
// SessionCancelBound after the cancel passes. A cancel later than now by no
// more than SessionCancelSkew counts as a cancel at now. A cancel later than
// that is refused: a row from a restored backup or from another version can
// hold any time, and a time in the future must not extend the bound.
func CheckSessionRenew(cancel SessionCancel, now time.Time) error {
	if !cancel.Requested {
		return nil
	}

	// Defense in depth: the subtraction below also refuses the zero Time,
	// because the age of a cancel at the year 1 is far over the bound. This
	// check stays so that a change of the arithmetic cannot make a cancel
	// with no time a young cancel. It does not rely on the store adapters.
	if cancel.At.IsZero() {
		return fmt.Errorf("%w: the cancel has no time", ErrClaimLost)
	}

	// Defense in depth: the store adapters record the time of a cancel from
	// the clock of the database, so a time in the future should not exist. This
	// check stays so that a row with such a time cannot extend the bound.
	if cancel.At.Sub(now) > SessionCancelSkew {
		return fmt.Errorf("%w: the cancel is later than now", ErrClaimLost)
	}

	if now.Sub(cancel.At) > SessionCancelBound {
		return fmt.Errorf("%w: the cancel is older than %v", ErrClaimLost, SessionCancelBound)
	}

	return nil
}

// Limits are the time limits of one launcher. The launcher owns the
// deadline of each step: it stops a step at its timeout. The deadline of
// the Job or the sandbox is a generous limit after which the platform
// stops a launcher that does not end.
type Limits struct {
	// Deadline is the longest time that the launcher may run. A Kubernetes
	// coordinator sets it as activeDeadlineSeconds of the Job, and a
	// machine coordinator ends the sandbox after it.
	Deadline time.Duration
	// Grace is the time from the first signal to SIGKILL: the termination
	// grace of the pod.
	Grace time.Duration
}

// LimitsFor returns the limits of a launcher that runs steps: the deadline
// is the sum of the timeout (job.DefaultStepTimeout for zero) and the grace
// period of each step, plus StartAllowance and ReportTime. The grace is the
// largest grace period of the steps, plus ReportTime.
//
// limit is the time limit of the phase (job.Execution.Timeout), or zero for none. The
// launcher stops the running step at that limit, so the deadline is at most the limit and
// the largest grace period, plus StartAllowance and ReportTime.
func LimitsFor(steps []job.Step, limit time.Duration) Limits {
	var deadline time.Duration

	maxGrace := GraceOther

	for i := range steps {
		s := &steps[i]

		t := s.Timeout
		if t == 0 {
			t = job.DefaultStepTimeout
		}

		g := GraceFor(s)
		deadline += t + g
		maxGrace = max(maxGrace, g)
	}

	if limit > 0 {
		deadline = min(deadline, limit+maxGrace)
	}

	return Limits{Deadline: StartAllowance + deadline + ReportTime, Grace: maxGrace + ReportTime}
}

// Kubernetes Jobs. The Kubernetes coordinator creates one Job for each
// claim, with backoffLimit 0, so Kubernetes never starts the launcher of a
// claim twice. A takeover is a new claim, so it gets a new Job.
const (
	// KubernetesBackoffLimit is the backoffLimit of every Job.
	KubernetesBackoffLimit = 0
	// KubernetesTokenAudience is the audience of the projected service
	// account token that the launcher sends to the coordinator.
	KubernetesTokenAudience = "opendustpan-coordinator" //nolint:gosec // An audience name, not a credential.
	// KubernetesTokenTTL is the lifetime of that token: the shortest that
	// Kubernetes allows.
	KubernetesTokenTTL = 10 * time.Minute
	// KubernetesJobTTL is ttlSecondsAfterFinished of a Job, so that a
	// person can read the pod for one hour after its end.
	KubernetesJobTTL = time.Hour
	// LabelOperation is the label of each Job and its pod with the durable
	// operation of the claim.
	LabelOperation = "opendustpan.org/operation"
	// LabelClaim is the label with the token of the claim.
	LabelClaim = "opendustpan.org/claim"
	// LabelRunner is the label with the ID of the runner.
	LabelRunner = "opendustpan.org/runner"
)

// KubernetesJobName returns the name of the Kubernetes Job of the claim
// with the claim token n on the operation op: "dustpan-" and the first 20
// hex characters of the SHA-256 of both. The name has 28 characters, a
// valid DNS label, and it is the same for each retry of the create, so a
// retry never makes a second Job for one claim.
func KubernetesJobName(op string, n int64) string {
	sum := sha256.Sum256([]byte(op + "/" + strconv.FormatInt(n, 10)))

	return "dustpan-" + hex.EncodeToString(sum[:])[:jobNameHex]
}

// jobNameHex is the number of hex characters of the hash in a Job name.
const jobNameHex = 20

// KubernetesJob is what the Kubernetes coordinator creates for one claim,
// apart from the pod template of the team. It names no Kubernetes type, so
// that this package needs no Kubernetes client.
type KubernetesJob struct {
	Name      string
	Namespace string
	Labels    map[string]string
	// Image is the image of the team, with the tools. The launcher runs in
	// it as the first process.
	Image string
	// LauncherImage holds the static launcher binary. An init container
	// copies it to a volume that the main container mounts. Its release is
	// the release of the coordinator.
	LauncherImage string
	// ServiceAccount is the service account of the pod: the identity that
	// the cloud trusts for the unit or the pool.
	ServiceAccount string
	// Args is the command line of the launcher (launcher.Args).
	Args []string
	// ActiveDeadline and TerminationGrace come from LimitsFor.
	ActiveDeadline   time.Duration
	TerminationGrace time.Duration
	// MemoryVolumeSize bounds the memory-backed volume of the credential
	// files.
	MemoryVolumeSize int64
}

// Cluster is the port of the Kubernetes coordinator to the Kubernetes API
// of its cluster. The adapter speaks to the API server with the service
// account of the coordinator, which needs to create, read, watch and
// delete Jobs and read pods in its namespace, and to create TokenReviews.
type Cluster interface {
	// CreateJob creates j. A Job of the same name that exists is not an
	// error: the create of a claim is safe to retry. It returns ErrInvalid
	// when the API server refuses j, wrapped with its message.
	CreateJob(ctx context.Context, j KubernetesJob) error
	// DeleteJob deletes the Job name and its pods, in the foreground. The
	// kubelet sends SIGTERM to the launcher, which sends SIGINT to the
	// step, and SIGKILL follows after TerminationGrace. A Job that does not
	// exist is not an error.
	DeleteJob(ctx context.Context, name string) error
	// JobEnded reports whether the Job name ended, and whether it failed
	// before its launcher opened a session, for example on an image pull
	// error. The coordinator then releases the claim. It returns
	// ErrNotFound for a Job that does not exist.
	JobEnded(ctx context.Context, name string) (ended, failedEarly bool, err error)
	// ReviewToken checks a projected service account token with a
	// TokenReview for KubernetesTokenAudience, and returns the pod that it
	// names. It returns ErrBadProof for a token that the API server does
	// not authenticate, of another audience, or with no pod.
	ReviewToken(ctx context.Context, token string) (PodIdentity, error)
	// Pod returns the identity of the pod name in the namespace of the
	// coordinator, with the labels of its Job, or ErrNotFound.
	Pod(ctx context.Context, name string) (PodIdentity, error)
}

// PodIdentity is a pod as a TokenReview or a read of the pod names it.
type PodIdentity struct {
	Namespace      string
	Name           string
	UID            string
	ServiceAccount string
	// Job is the name of the Job that owns the pod, from its owner
	// reference. It is empty in a TokenReview.
	Job    string
	Labels map[string]string
}

// CheckHandoffPod checks that the pod of a TokenReview may get the handoff
// token of the claim with the Job name want: the pod of the review and the
// pod that the API server reads have the same namespace, name and UID and
// service account, the pod belongs to the Job want, and its labels name
// the same claim. It returns ErrBadProof otherwise. A pod gets the handoff
// token of its own claim only, so a pod of another Job, or a pod that a
// person created with the same labels, gets nothing.
func CheckHandoffPod(reviewed, read PodIdentity, want KubernetesJob) error {
	switch {
	case reviewed.UID == "" || reviewed.UID != read.UID:
		return fmt.Errorf("%w: the pod of the token is not the pod that the API server reads", ErrBadProof)
	case reviewed.Namespace != want.Namespace || read.Namespace != want.Namespace || reviewed.Name != read.Name:
		return fmt.Errorf("%w: the pod %s/%s is not in the namespace of the Job", ErrBadProof, reviewed.Namespace,
			reviewed.Name)
	case reviewed.ServiceAccount != want.ServiceAccount || read.ServiceAccount != want.ServiceAccount:
		return fmt.Errorf("%w: the pod runs as another service account", ErrBadProof)
	case read.Job != want.Name:
		return fmt.Errorf("%w: the pod does not belong to Job %s", ErrBadProof, want.Name)
	case read.Labels[LabelClaim] != want.Labels[LabelClaim] ||
		read.Labels[LabelOperation] != want.Labels[LabelOperation]:
		return fmt.Errorf("%w: the labels of the pod name another claim", ErrBadProof)
	default:
		return nil
	}
}

// Sandbox is the port of the machine coordinator to one isolation kind on
// its host. Each claim gets a new sandbox, and the coordinator destroys it
// after the launcher ends. A microVM for each phase on a Firecracker host
// is a sandbox. A cloud VM for each phase is not in this design.
type Sandbox interface {
	// Isolation names the kind of the sandbox.
	Isolation() Isolation
	// Check checks that the host can start the sandbox: for example that
	// /dev/kvm exists for Firecracker, or that the gVisor runtime runs. It
	// returns ErrInvalid with the reason. The coordinator calls it before
	// it joins and before each claim.
	Check(ctx context.Context) error
	// Start starts the launcher in a new sandbox with spec, and writes the
	// handoff token to it through the Handoff of the isolation kind. It
	// returns a handle to the sandbox.
	Start(ctx context.Context, spec SandboxSpec, handoffToken io.Reader) (SandboxHandle, error)
}

// SandboxSpec is what a machine coordinator starts for one claim.
type SandboxSpec struct {
	// Name is unique on the host for the claim: KubernetesJobName gives
	// it.
	Name string
	// Image is the image of the team, with the tools.
	Image string
	// Args is the command line of the launcher (launcher.Args).
	Args []string
	// Env holds the environment variables of the steps. The coordinator
	// sets only the four proxy variables there (HTTP_PROXY, HTTPS_PROXY,
	// http_proxy, https_proxy), and a sandbox adapter reads them, so that
	// they reach the environment of the steps.
	Env []string
	// ProxySocket is the path on the host of the Unix socket of the job proxy
	// of the claim. Only the coordinator sets it, and only for a claim with
	// proxy rules on firecracker or gvisor. The adapter then gives the sandbox
	// no network but loopback, gives it this socket and no other socket of the
	// host, and starts the forward mode of the launcher before the launcher.
	// It is empty for each other claim, whose sandbox keeps its network.
	ProxySocket string
	// Deadline ends the sandbox: SIGINT to the launcher, then SIGKILL
	// after Grace.
	Deadline time.Duration
	Grace    time.Duration
	// MemoryVolumeSize bounds the memory-backed volume of the credential
	// files.
	MemoryVolumeSize int64
	// CPU and Memory bound the sandbox. Zero takes the defaults of the
	// coordinator.
	CPU    int
	Memory int64
	// StepUID and StepGID are the user and the group of the steps. Both zero
	// means no step user: the steps run as the launcher user. CheckStepUser
	// gives the rules.
	StepUID uint32
	StepGID uint32
}

// CheckStepUser checks the step user of a sandbox on the isolation iso. No
// step user (both IDs 0) is always valid. A step user is valid only on
// firecracker and gvisor, with a user and a group from 1 to MaxStepID. It
// returns ErrInvalid with the reason otherwise.
func CheckStepUser(iso Isolation, uid, gid uint32) error {
	if uid == 0 && gid == 0 {
		return nil
	}

	if iso != IsolationFirecracker && iso != IsolationGVisor {
		return fmt.Errorf("%w: a step user is for the isolation firecracker or gvisor only, not %s",
			ErrInvalid, iso)
	}

	if uid == 0 || gid == 0 {
		return fmt.Errorf("%w: the step user must have a user and a group, and neither can be 0", ErrInvalid)
	}

	if uid > MaxStepID || gid > MaxStepID {
		return fmt.Errorf("%w: the step user must have a user and a group of at most %d", ErrInvalid, MaxStepID)
	}

	return nil
}

// SandboxHandle is one started sandbox.
type SandboxHandle interface {
	// Wait waits for the launcher to end and returns its exit code.
	Wait(ctx context.Context) (int, error)
	// Interrupt sends SIGINT to the launcher. The launcher stops its step
	// with the rules of the grace periods.
	Interrupt(ctx context.Context) error
	// Destroy ends the sandbox with SIGKILL, if it runs, and deletes its
	// files and its memory-backed volume. It is safe to call more than
	// once.
	Destroy(ctx context.Context) error
}
