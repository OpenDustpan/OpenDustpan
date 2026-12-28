// Package runner defines runner pools, runners and the rules of the runner
// protocol: the identities and tokens of a runner, the skew between the
// releases of the server and of a runner, and the ports of the
// coordinators that start a launcher for each claimed phase or sweep.
//
// A runner pool belongs to one namespace and has a fixed purpose: it runs
// the phases of jobs, or it runs sweeps with a read-only identity. A runner
// belongs to one pool. It is a long-lived process that the team hosts: a
// coordinator of the kind kubernetes, which starts one Kubernetes Job for
// each claimed phase, or of the kind machine, which starts one sandbox for
// each claimed phase on its own host. Inside the Job or the sandbox, the
// launcher runs the steps as argument lists, with no shell.
//
// The package is tool-neutral. It never imports a store adapter, a
// transport or a tool package. The server side of the protocol lives in an
// HTTP adapter, and calls the ports of this package and of package job.
package runner

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var (
	// ErrInvalid reports a request with an empty or bad field.
	ErrInvalid = errors.New("runner request is not valid")
	// ErrInvalidHelper wraps ErrInvalid for a git credential setting with a
	// helper that the pool cannot store. Its text names the field and the
	// rule, so that the answer says what to change.
	ErrInvalidHelper = fmt.Errorf("%w: gitCredentials.helper must be a bare git-credential- name or a clean "+
		"absolute path of letters, digits and the characters . _ / -, and needs gitCredentials.mode custom",
		ErrInvalid)
	// ErrNotFound reports a pool, a runner or a token that the store does
	// not know, or that the caller cannot see.
	ErrNotFound = errors.New("runner pool, runner or token not found")
	// ErrAlreadyExists reports a pool name that the namespace already has.
	ErrAlreadyExists = errors.New("runner pool already exists")
	// ErrImmutable reports a change to a field that cannot change after the
	// creation of a pool: its purpose and its namespace.
	ErrImmutable = errors.New("this field of the runner pool cannot change")
	// ErrPoolRequired reports a start without a usable runner pool. It is
	// job.ErrPoolRequired, so that the job service knows the refusal too.
	ErrPoolRequired = job.ErrPoolRequired
	// ErrPoolInUse reports a delete of a pool that a job that did not end,
	// or a sweep target, still names.
	ErrPoolInUse = errors.New("runner pool is in use")
	// ErrLimit reports a create above a limit of this package.
	ErrLimit = errors.New("too many runner pools, runners or join tokens")
	// ErrTokenUsed reports a join token or a handoff token that a request
	// already used. Each is good for one use.
	ErrTokenUsed = errors.New("token is already used")
	// ErrTokenExpired reports a join token or a handoff token after its
	// expiry.
	ErrTokenExpired = errors.New("token is expired")
	// ErrKeyExpired reports a runner key older than MaxKeyAge. The runner
	// must join again with a new join token.
	ErrKeyExpired = errors.New("runner key is expired")
	// ErrBadProof reports a request whose proof of possession does not
	// match the key of the runner or of the job session: a bad signature, a
	// time outside ProofWindow, or a body hash that does not match.
	ErrBadProof = errors.New("proof of possession is not valid")
	// ErrRetired reports a request of a runner that an administrator
	// retired.
	ErrRetired = errors.New("runner is retired")
	// ErrPurpose reports work for a pool of the other purpose: a job that
	// names a pool for sweeps, or a sweep target that names a pool for jobs.
	ErrPurpose = errors.New("runner pool has another purpose")
	// ErrConflict reports a request that conflicts with the state of the
	// store: a handoff token for a claim that has a job session already.
	ErrConflict = errors.New("runner request conflicts with the state of the store")
	// ErrRunnerOnline reports a join with the name of a runner that is not
	// offline and whose key is not expired. A join again is only for an
	// offline runner or a runner that must join again (Runner.CanRejoin).
	ErrRunnerOnline = errors.New("a runner with this name is online")
	// ErrReplay reports a proof whose nonce the server saw before for the
	// same subject, on a path that NeedsNonce names.
	ErrReplay = errors.New("proof of possession is a replay")
	// ErrProofStale reports a proof whose NonceExpiry passed on the clock of
	// the database, on a path that NeedsNonce names. The store may have
	// deleted its nonce, so it cannot tell if the proof is a replay. A proof
	// inside ProofWindow has this error only when the clock of the instance
	// is behind the clock of the database.
	ErrProofStale = errors.New("proof of possession is too old on the clock of the database: " +
		"synchronize the clocks of the server instances")
	// ErrSessionOpen reports a renewal by the runner of a claim whose
	// launcher opened its job session. The launcher renews the claim from
	// then on. The runner stops its renewals and leaves the Job or the
	// sandbox alone. It is not a lost claim.
	ErrSessionOpen = errors.New("the launcher of the claim holds a job session")
	// ErrClaimLost reports a handoff token, a session or a write for a
	// claim that is no longer the live claim of its operation. It wraps
	// durable.ErrClaimLost.
	ErrClaimLost = fmt.Errorf("claim of the runner is lost: %w", durable.ErrClaimLost)
	// ErrWrongRunner reports a request for a claim that another runner holds.
	// It wraps ErrClaimLost, so a caller that checks for ErrClaimLost
	// still matches, and the answer to the runner does not change.
	ErrWrongRunner = fmt.Errorf("%w: the claim belongs to another runner", ErrClaimLost)
	// ErrSessionWaitPassed reports a renewal of a claim that has no job
	// session after MaxSessionWait. The claim is lost. The store changes
	// nothing: the caller releases the claim through the job.Claimer or
	// the sweep claimer of the purpose of its pool.
	ErrSessionWaitPassed = fmt.Errorf("%w: no job session within the session wait limit", ErrClaimLost)
	// ErrVersionUnsupported reports a runner or a launcher release outside
	// the skew that the server accepts (CheckSkew).
	ErrVersionUnsupported = errors.New("runner release is not supported by this server")
	// ErrVersionAhead reports a runner or a launcher release that is newer
	// than the server, for example during a rolling deploy or after a
	// rollback of the server. The caller retries with backoff for
	// VersionAheadLimit at most (CheckVersionAhead). It does not wrap
	// ErrVersionUnsupported.
	ErrVersionAhead = errors.New("runner release is newer than this server")
)

// ID prefixes of this package. The server makes each ID with a random part
// after the prefix.
const (
	// PoolIDPrefix starts the ID of a runner pool.
	PoolIDPrefix = "rp-"
	// RunnerIDPrefix starts the ID of a runner.
	RunnerIDPrefix = "rn-"
	// JoinTokenIDPrefix starts the ID of a join token. The ID is not the
	// secret.
	JoinTokenIDPrefix = "rjt-"
	// SessionIDPrefix starts the ID of a job session.
	SessionIDPrefix = "rjs-"
)

// Purpose is what the runners of a pool run. It is fixed at the creation of
// the pool.
type Purpose string

// The purposes of a pool.
const (
	// PurposeJobs runs the phases of runner jobs. A runner of the pool
	// claims only the durable kind job.RunnerKind of its pool.
	PurposeJobs Purpose = "jobs"
	// PurposeSweeps runs sweeps of unmanaged resources with a read-only
	// identity. A runner of the pool claims only SweepKind of its pool. No
	// job can name the pool.
	PurposeSweeps Purpose = "sweeps"
)

// Valid reports whether p is one of the purposes of this package.
func (p Purpose) Valid() bool {
	return p == PurposeJobs || p == PurposeSweeps
}

// SweepKindPrefix starts the durable kind of a sweep for a pool. The kind of a
// sweep for the pool with the ID p is SweepKindPrefix + p.
const SweepKindPrefix = "unmanaged.sweep."

// SweepKind returns the durable kind of the sweeps of the pool with the ID
// pool.
func SweepKind(pool string) durable.Kind {
	return durable.Kind(SweepKindPrefix + pool)
}

// ClaimKinds returns the durable kinds that a runner of p claims: the kind
// of the phases of the pool for PurposeJobs, and the kind of its sweeps for
// PurposeSweeps. It returns ErrInvalid for an unknown purpose. A runner never
// sends kinds: the server takes them from the pool of the runner, so a
// runner cannot claim the work of another pool or of the other purpose.
func ClaimKinds(p *Pool) ([]durable.Kind, error) {
	switch p.Purpose {
	case PurposeJobs:
		return []durable.Kind{job.RunnerKind(p.ID)}, nil
	case PurposeSweeps:
		return []durable.Kind{SweepKind(p.ID)}, nil
	default:
		return nil, fmt.Errorf("%w: unknown purpose %q", ErrInvalid, p.Purpose)
	}
}

// CheckJobPool checks that a runner job may name p: p belongs to the
// namespace ns of the unit and has PurposeJobs. It returns ErrInvalid for a
// pool of another namespace and ErrPurpose for a pool for sweeps. The runner
// executor calls it from job.Executor.Phases.
func CheckJobPool(p *Pool, ns namespace.Name) error {
	if p.Namespace != ns {
		return fmt.Errorf("%w: pool %s belongs to namespace %s, not %s", ErrInvalid, p.ID, p.Namespace, ns)
	}

	if p.Purpose != PurposeJobs {
		return fmt.Errorf("%w: pool %s runs %s, not jobs", ErrPurpose, p.ID, p.Purpose)
	}

	return nil
}

// Limits of pools, runners and tokens. Installation settings can change
// them later.
const (
	// MaxPoolsPerNamespace bounds the pools of one namespace.
	MaxPoolsPerNamespace = 50
	// MaxRunnersPerPool bounds the runners of one pool that are not
	// retired.
	MaxRunnersPerPool = 1000
	// MaxOpenJoinTokens bounds the join tokens of one pool that are not
	// used, revoked or expired.
	MaxOpenJoinTokens = 100
	// DefaultConcurrency is the number of phases or sweeps that one runner
	// runs at a time, unless the pool sets more.
	DefaultConcurrency = 1
	// MaxConcurrency bounds the concurrency of a runner.
	MaxConcurrency = 64
	// MaxNameLength bounds the name of a pool and of a runner.
	MaxNameLength = 63
	// MaxLabels bounds the labels of a runner. It is the bound of the
	// required labels of a job, so a runner can hold each set that a job
	// requires.
	MaxLabels = job.MaxLabels
)

// Leases of a claim. The lease of a pool is the time from a claim or a
// renewal to its expiry. A holder renews after a third of the lease, so one
// lost renewal does not lose the claim.
const (
	// DefaultLease is the lease of a pool that sets none.
	DefaultLease = 90 * time.Second
	// MinLease is the shortest lease of a pool.
	MinLease = 30 * time.Second
	// MaxLease is the longest lease of a pool. A longer lease makes a
	// takeover after a lost runner slower.
	MaxLease = 10 * time.Minute
)

// renewParts is the number of renewals in one lease.
const renewParts = 3

// RenewEvery returns the time between two renewals of a claim with the
// lease d: a third of d.
func RenewEvery(d time.Duration) time.Duration {
	return d / renewParts
}

// Pool is a runner pool: the runners of one namespace that run one purpose.
type Pool struct {
	// ID has the prefix PoolIDPrefix.
	ID        string
	Namespace namespace.Name
	// Name is unique in the namespace: lowercase letters, digits and '-',
	// at most MaxNameLength.
	Name string
	// Purpose is fixed at creation. A change fails with ErrImmutable.
	Purpose Purpose
	// Lease is the lease of each claim of a runner of the pool, from
	// MinLease to MaxLease. Zero takes DefaultLease.
	Lease time.Duration
	// Concurrency is the number of phases or sweeps that each runner of the
	// pool runs at a time, from 1 to MaxConcurrency. Zero takes
	// DefaultConcurrency.
	Concurrency int
	// Isolation lists the isolation kinds that a runner of the pool may
	// use. A runner that joins with another kind fails with ErrInvalid.
	// Empty allows every kind but IsolationProcess.
	Isolation []Isolation
	// GitCredentials tells what a step gets when its tool runs git, for
	// example to get an OpenTofu module.
	GitCredentials GitCredentials
	// PodCheck tells which parts of the admitted pod of an operation the
	// coordinator checks. Empty takes PodCheckDesigned.
	PodCheck  PodCheck
	CreatedAt time.Time
	UpdatedAt time.Time
}

// ReadOnly reports whether the runners of p run with a read-only identity:
// a pool for sweeps. The console and the guide tell the team to give the
// hosts of such a pool a role that cannot write. The server cannot check
// the role of a host.
func (p *Pool) ReadOnly() bool {
	return p.Purpose == PurposeSweeps
}

// EffectiveLease returns the lease of p, with DefaultLease for zero.
func (p *Pool) EffectiveLease() time.Duration {
	if p.Lease == 0 {
		return DefaultLease
	}

	return p.Lease
}

// EffectiveConcurrency returns the concurrency of p, with
// DefaultConcurrency for zero.
func (p *Pool) EffectiveConcurrency() int {
	if p.Concurrency == 0 {
		return DefaultConcurrency
	}

	return p.Concurrency
}

// EffectivePodCheck returns the pod check of p, with PodCheckDesigned for
// empty.
func (p *Pool) EffectivePodCheck() PodCheck {
	if p.PodCheck == "" {
		return PodCheckDesigned
	}

	return p.PodCheck
}

// PodCheck tells which parts of the admitted pod of an operation the
// coordinator checks.
type PodCheck string

// The pod checks.
const (
	// PodCheckDesigned checks each container, volume and mount that the
	// design of the pod names, and ignores a container or a volume that the
	// cluster added. It is the default.
	PodCheckDesigned PodCheck = "designed"
	// PodCheckStrict also refuses each container and each volume that the
	// design of the pod does not name.
	PodCheckStrict PodCheck = "strict"
)

// Valid reports whether c is PodCheckDesigned or PodCheckStrict. Empty is not
// valid: the caller takes the effective value first.
func (c PodCheck) Valid() bool {
	return c == PodCheckDesigned || c == PodCheckStrict
}

// Allows reports whether a runner of p may use the isolation kind k.
func (p *Pool) Allows(k Isolation) bool {
	if len(p.Isolation) == 0 {
		return k.Valid() && k != IsolationProcess
	}

	return slices.Contains(p.Isolation, k)
}

var namePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// ValidName reports whether s is a valid name of a pool or a runner.
func ValidName(s string) bool {
	return len(s) <= MaxNameLength && namePattern.MatchString(s)
}

// FieldError is the error of a field of a pool that is not valid. It wraps
// ErrInvalid. Its field and its rule are constant text. The error never
// holds the value that the caller sent.
type FieldError struct {
	field string
	rule  string
}

// fieldText is the type of the text of a FieldError. Only a constant converts
// to it without a cast, and the type has no name outside this package, so
// another package cannot pass a plain string variable. A generic function
// with a type parameter of the form ~string can still convert one, so review
// each caller.
type fieldText string

// NewFieldError makes a FieldError. The field and the rule are constant
// text: the compiler refuses a plain string variable. A generic function can
// still convert one, so review each caller.
func NewFieldError(field, rule fieldText) *FieldError {
	return &FieldError{field: string(field), rule: string(rule)}
}

// NewFieldRangeError makes a FieldError with the rule "use lo to hi unit.".
// The field and the unit are constant text. The bounds are numbers.
func NewFieldRangeError(field, unit fieldText, lo, hi int64) *FieldError {
	return newFieldErrorf(field, "use %d to %d %s.", lo, hi, string(unit))
}

// newFieldErrorf makes a FieldError from a constant field, a constant format
// and constant arguments of this package.
func newFieldErrorf(field, format fieldText, args ...any) *FieldError {
	return &FieldError{field: string(field), rule: fmt.Sprintf(string(format), args...)}
}

// Field returns the name of the field in the request, for example "lease".
func (e *FieldError) Field() string { return e.field }

// Sentence returns the field and the rule as one sentence, for an answer to
// the caller. It holds no input of the caller.
func (e *FieldError) Sentence() string { return e.field + ": " + e.rule }

// Error returns the text of ErrInvalid with the sentence of the field.
func (e *FieldError) Error() string { return ErrInvalid.Error() + ": " + e.Sentence() }

// Unwrap returns ErrInvalid.
func (e *FieldError) Unwrap() error { return ErrInvalid }

// Validate checks the fields of p that a caller sets. It returns a
// *FieldError, which wraps ErrInvalid, for a name that is not valid, a
// purpose that is missing or unknown, a lease outside MinLease to MaxLease, a
// concurrency outside 1 to MaxConcurrency, an unknown isolation kind, an
// unknown pod check, or an unknown git credential mode. It returns an error that wraps
// ErrInvalidHelper for a custom git credential helper that is not a bare
// git-credential- name or a clean absolute path. No error holds the value
// that the caller sent.
func (p *Pool) Validate() error {
	switch {
	case !ValidName(p.Name):
		return newFieldErrorf("name",
			"use 1 to %d lowercase letters, digits and '-'. Start and end with a letter or digit.", MaxNameLength)
	case !p.Purpose.Valid():
		return newFieldErrorf("purpose", "use %s or %s.", PurposeJobs, PurposeSweeps)
	case p.Lease != 0 && (p.Lease < MinLease || p.Lease > MaxLease):
		return newFieldErrorf("lease", "use 0, or %d to %d milliseconds.",
			MinLease.Milliseconds(), MaxLease.Milliseconds())
	case p.Concurrency < 0 || p.Concurrency > MaxConcurrency:
		return NewFieldRangeError("concurrency", "phases", 0, MaxConcurrency)
	case !p.EffectivePodCheck().Valid():
		return newFieldErrorf("podCheck", "use %s or %s.", PodCheckDesigned, PodCheckStrict)
	}

	for _, k := range p.Isolation {
		if !k.Valid() {
			return newFieldErrorf("isolation", "use %s, %s, %s or %s.",
				IsolationKubernetes, IsolationFirecracker, IsolationGVisor, IsolationProcess)
		}
	}

	return p.GitCredentials.Validate()
}

// CheckUpdate checks a change of the pool old to next. It returns
// ErrImmutable for a change of the ID, the namespace or the purpose, and
// the error of next.Validate otherwise.
func CheckUpdate(old, next *Pool) error {
	switch {
	case old.ID != next.ID, old.Namespace != next.Namespace:
		return fmt.Errorf("%w: the ID and the namespace of a pool never change", ErrImmutable)
	case old.Purpose != next.Purpose:
		return fmt.Errorf("%w: the purpose of pool %s is %s and never changes: create a pool for %s",
			ErrImmutable, old.ID, old.Purpose, next.Purpose)
	default:
		return next.Validate()
	}
}

// GitCredentialMode tells what a step gets when its tool runs git.
type GitCredentialMode string

// The git credential modes.
const (
	// GitCredentialsNone gives no git credential to a step. A tool that
	// runs git reaches only public repositories. It is the default.
	GitCredentialsNone GitCredentialMode = "none"
	// GitCredentialsForge makes the launcher the git credential helper of
	// the step. It answers a short-lived token of the forge connection of
	// the job that reads only the repository of the code location of the
	// job, for the host of that repository only.
	GitCredentialsForge GitCredentialMode = "forge"
	// GitCredentialsCustom names a credential helper program of the team,
	// in the image of the step. Git starts it with no shell.
	GitCredentialsCustom GitCredentialMode = "custom"
)

// GitCredentials is the git credential setting of a pool.
type GitCredentials struct {
	// Mode is empty or GitCredentialsNone for no credential.
	Mode GitCredentialMode
	// Helper is the program of GitCredentialsCustom: a bare name that
	// starts with git-credential-, or a clean absolute path, of the
	// characters that HelperRune allows. Git config gives a helper that
	// starts with '!' to a shell, so such a value is refused.
	Helper string
}

// Validate returns an error that wraps ErrInvalid for an unknown mode. It
// returns an error that wraps ErrInvalidHelper for a helper with a mode
// other than GitCredentialsCustom, or a helper that is not a bare
// git-credential- name or a clean absolute path of the characters that
// HelperRune allows.
func (g GitCredentials) Validate() error {
	switch g.Mode {
	case "", GitCredentialsNone, GitCredentialsForge:
		if g.Helper != "" {
			return fmt.Errorf("%w: the mode is %q", ErrInvalidHelper, g.Mode)
		}

		return nil
	case GitCredentialsCustom:
		return validateHelper(g.Helper)
	default:
		return newFieldErrorf("gitCredentials.mode", "use %s, %s or %s.",
			GitCredentialsNone, GitCredentialsForge, GitCredentialsCustom)
	}
}

// validateHelper checks the program of a custom git credential helper.
func validateHelper(h string) error {
	// Defense in depth: launcher.GitConfig refuses such a character too; this
	// check stays so that a pool never stores a helper that could add a line
	// to the git configuration of a step, or that git reads as another value.
	if strings.ContainsFunc(h, notHelperRune) {
		return fmt.Errorf("%w: it holds a character that is not allowed", ErrInvalidHelper)
	}

	bare := strings.HasPrefix(h, "git-credential-") && len(h) > len("git-credential-") && !strings.Contains(h, "/")
	absolute := strings.HasPrefix(h, "/") && cleanAbs(h)

	if !bare && !absolute {
		return fmt.Errorf("%w: it is neither", ErrInvalidHelper)
	}

	return nil
}

// cleanAbs reports whether p is an absolute path with no empty, '.' or '..'
// element and no trailing '/'.
func cleanAbs(p string) bool {
	if len(p) < 2 || strings.HasSuffix(p, "/") || strings.ContainsRune(p, 0) {
		return false
	}

	for part := range strings.SplitSeq(p[1:], "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}

	return true
}

// HelperRune reports whether r may be in the program of a git credential
// helper: an ASCII letter or digit, or one of . _ / -. Git reads a space, a
// quote, a backslash, '#', ';' and '!' in a configuration value as syntax,
// and a control character can add a line, so the set holds none of them.
// The check of a pool and the launcher both use this set.
func HelperRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
		r == '.' || r == '_' || r == '/' || r == '-'
}

// notHelperRune reports whether r may not be in the program of a git
// credential helper.
func notHelperRune(r rune) bool {
	return !HelperRune(r)
}
