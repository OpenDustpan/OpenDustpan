// Package writebacksvc is the write-back of the server. The Service is the
// executor: it takes the deliver phase of a write-back job, writes the edits of
// the job to the Git host as one commit, and opens a review request for it,
// unless the job has the delivery direct-push. The Cleaner takes back what a job
// that ended without success left on the Git host.
//
// The job is the only input of a run. The base commit, the branch and the
// delivery are fixed at the start of the job, so each run of the phase makes
// the same bytes. A run that takes over looks for the commit of the job before
// it commits, so a job never has two commits.
//
// No reason of a job, audit entry or comment of the package holds a value of
// an edit or a text of the Git host.
package writebacksvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const (
	// maxAttempts is the most calls for one step while the Git host does not
	// answer.
	maxAttempts = 5
	// maxClaims is the most claims of one phase that can start a commit. A claim
	// that only waited for its share of the calls does not count. A server that stops in each run does not try for
	// ever.
	maxClaims = 10
	// giveUpAfter is the time from the first claim in which maxClaims ends no
	// job.
	giveUpAfter = time.Hour
	// firstBackoff is the wait after the first failed call. Each next wait is
	// two times as long.
	firstBackoff = 2 * time.Second
	// maxBackoff is the longest wait, also when the Git host asks for more.
	maxBackoff = time.Minute
	// lease is the time from a claim or a renewal to its expiry. The run renews
	// it before each call, and one call and one wait end well before it.
	lease = 5 * time.Minute
	// callTimeout ends one call to the Git host.
	callTimeout = time.Minute
	// DefaultPollEvery is the wait after a claim that found no work.
	DefaultPollEvery = 5 * time.Second
	// errorWait is the wait after a run that ended with an error of the server.
	errorWait = 10 * time.Second
)

// Host is the part of a forge connection that write-back uses.
type Host interface {
	Files
	Writes
}

// Files reads the repository.
type Files interface {
	Head(ctx context.Context, repo, ref string) (forge.Commit, error)
	Reader
}

// Reader reads the files of a commit. It writes nothing.
type Reader interface {
	ReadFile(ctx context.Context, repo, commit, filePath string, limit int64) (forge.File, error)
	Tree(ctx context.Context, repo, commit, dir string, limit int) ([]forge.TreeEntry, error)
}

// Writes makes and finds the commit and the review request of a job.
type Writes interface {
	Capabilities() forge.Capabilities
	Commit(ctx context.Context, repo string, req forge.CommitRequest) (forge.Commit, error)
	FindCommit(ctx context.Context, repo, ref string, d forge.Delivery, since time.Time) (forge.Commit, error)
	OpenReview(ctx context.Context, repo string, req forge.ReviewRequest) (forge.Review, error)
	FindReview(ctx context.Context, repo, branch, target string) (got forge.Review, own bool, err error)
	FindReviewCommit(ctx context.Context, repo, id string, d forge.Delivery, since time.Time) (forge.Commit, error)
}

// OpenHost opens the forge connection id of a namespace. e is the entry for the
// audit of a refusal.
type OpenHost func(ctx context.Context, e audit.Entry, ns namespace.Name, id string) (Host, error)

// Pools tells whether a namespace has a runner pool for jobs. It returns
// runner.ErrPoolRequired when it has none.
type Pools interface {
	RequireJobPool(ctx context.Context, ns namespace.Name) error
}

// Starter is the principal who started a job, as a commit shows it.
type Starter struct {
	// Name is the display name. It can be empty.
	Name string
	// Address is an email address that the server knows to belong to the
	// principal, or empty. A commit makes it visible to each reader of the
	// repository. An address that nobody checked must stay out: it can name a
	// different person.
	Address string
}

// People gives the principal with a stable ID as a commit through the
// connection of the namespace ns shows it. The connection decides whether the
// address of a linked account names the same person on its Git host. It returns
// the zero Starter for an empty ID and for a principal that does not exist.
type People interface {
	Starter(ctx context.Context, ns namespace.Name, connection, principalID string) (Starter, error)
}

// Auditor appends an audit entry.
type Auditor interface {
	Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error)
}

// Claimer takes, keeps and ends the claims of the deliver phases. job.DurableClaimer implements
// it. EndWithoutPush is not part of job.Claimer, so that the runner protocol cannot reach it.
type Claimer interface {
	job.Claimer
	// EndWithoutPush records that the direct push of c made no commit, and ends the claim. Its
	// rules and its errors are the ones of job.DurableClaimer.EndWithoutPush.
	EndWithoutPush(ctx context.Context, c job.PhaseClaim, cause job.NoPushCause, message string) error
}

// Config holds the dependencies of a Service. Every field without a default is
// required.
type Config struct {
	Claimer  Claimer
	Recorder job.Recorder
	OpenHost OpenHost
	// Ready returns an error when the installation takes no writes. The executor
	// asks before each claim. It returns durable.ErrNoWork in maintenance mode, so
	// that the executor waits and logs nothing.
	Ready  func(ctx context.Context) error
	Pools  Pools
	People People
	Audit  Auditor
	// Owner names this instance in the claims that it takes.
	Owner string
	// PollEvery is the wait after a claim that found no work. Zero takes
	// DefaultPollEvery.
	PollEvery time.Duration
	// Wait waits for d, or returns the error of ctx. Nil takes a timer.
	Wait func(ctx context.Context, d time.Duration) error
	// Now is the clock. Nil takes time.Now.
	Now func() time.Time
	// Logger is required. It never gets a value of an edit.
	Logger *slog.Logger
}

// incomplete reports whether a required dependency is missing.
func (cfg *Config) incomplete() bool {
	return cfg.Claimer == nil || cfg.Recorder == nil || cfg.OpenHost == nil || cfg.Ready == nil || cfg.Pools == nil ||
		cfg.People == nil ||
		cfg.Audit == nil ||
		cfg.Owner == "" ||
		cfg.Logger == nil
}

// Service is the write-back executor.
type Service struct {
	cfg        Config
	starts     *budget
	deliveries *budget
}

var _ job.Executor = (*Service)(nil)

// New returns the executor. It returns ErrConfig when a dependency is missing.
func New(cfg Config) (*Service, error) {
	if cfg.incomplete() {
		return nil, fmt.Errorf("%w: a dependency is missing", ErrConfig)
	}

	if cfg.PollEvery <= 0 {
		cfg.PollEvery = DefaultPollEvery
	}

	if cfg.Wait == nil {
		cfg.Wait = wait
	}

	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	return &Service{
		cfg: cfg, starts: newBudget(startsPerWindow, ErrTooManyStarts),
		deliveries: newBudget(deliveriesPerWindow, errBusy),
	}, nil
}

// Kind implements job.Executor.
func (s *Service) Kind() job.ExecutorKind { return job.ExecutorWriteBack }

// Base returns the head of the branch of the code location of spec: the base
// commit of a new job. It checks the edits first, so an edit that cannot work
// makes no call to the Git host. spec has no base commit yet.
func (s *Service) Base(ctx context.Context, spec *job.Spec) (string, error) {
	if _, err := checkedEdits(spec); err != nil {
		return "", err
	}

	ns := spec.Unit.Namespace()

	err := s.starts.take(connectionKey(ns, spec.Location.Connection), s.cfg.Now())
	if err != nil {
		return "", err
	}

	host, err := s.cfg.OpenHost(ctx, s.entry(ns, spec, "", ""), ns, spec.Location.Connection)
	if err != nil {
		return "", fmt.Errorf("open the Git host connection: %w", err)
	}

	err = checkPush(host, spec.Delivery)
	if err != nil {
		return "", err
	}

	head, err := host.Head(ctx, spec.Location.Repository, spec.Location.Ref)
	if err != nil {
		return "", fmt.Errorf("read the branch of the code location: %w", err)
	}

	return head.ID, nil
}

// Phases implements job.Executor. It makes the edit one time on the files at
// the base commit and throws the result away. So an edit that cannot work, or
// that names a secret, gives an error before the server stores it. An edit that
// changes nothing is job.ErrInvalid.
func (s *Service) Phases(ctx context.Context, spec job.Spec) ([]job.PhaseKind, error) {
	ed, err := newEdits(&spec)
	if err != nil {
		return nil, err
	}

	ns := spec.Unit.Namespace()

	// Defense in depth: the start of the job checks the pool too. This check
	// stays so that a new caller cannot start a job in a namespace with no
	// pool. The deliver phase checks it again and does not rely on this one.
	err = s.cfg.Pools.RequireJobPool(ctx, ns)
	if err != nil {
		return nil, fmt.Errorf("start a write-back: %w", err)
	}

	host, err := s.cfg.OpenHost(ctx, s.entry(ns, &spec, "", ""), ns, spec.Location.Connection)
	if err != nil {
		return nil, fmt.Errorf("open the Git host connection: %w", err)
	}

	err = checkPush(host, spec.Delivery)
	if err != nil {
		return nil, err
	}

	_, err = ed.changes(ctx, readerOf(host))
	if err != nil {
		return nil, startError(err)
	}

	return []job.PhaseKind{job.PhaseDeliver}, nil
}

// checkPush refuses a connection that cannot write what the delivery needs.
func checkPush(host Host, d job.Delivery) error {
	can := host.Capabilities()
	if !can.Has(forge.CapCommit) || d == job.DeliveryReviewRequest && !can.Has(forge.CapReview) {
		return fmt.Errorf("%w: the Git host connection has no push access", job.ErrInvalid)
	}

	return nil
}

// Run takes deliver phases until ctx ends. It runs one phase at a time.
func (s *Service) Run(ctx context.Context) {
	for ctx.Err() == nil {
		pause := time.Duration(0)

		switch err := s.RunOnce(ctx); {
		case err == nil:
		case errors.Is(err, durable.ErrNoWork):
			pause = s.cfg.PollEvery
		default:
			pause = errorWait

			if ctx.Err() == nil {
				s.cfg.Logger.WarnContext(ctx, "write-back run failed", slog.String("error", durable.ErrorClass(err)))
			}
		}

		if pause > 0 && s.cfg.Wait(ctx, pause) != nil {
			return
		}
	}
}

// RunOnce takes one deliver phase and ends it. It returns durable.ErrNoWork
// when no phase waits. A phase that must wait for its share of the calls to the
// Git host goes back to the queue, and that is no error. A phase that failed for a reason of the edit or of the
// Git host is no error: the job tells the reason.
func (s *Service) RunOnce(ctx context.Context) error {
	// A claim that can record nothing only counts against the job.
	if err := limited(ctx, s.cfg.Ready); err != nil {
		return fmt.Errorf("ask for the state of the installation: %w", err)
	}

	var a job.Assignment

	err := limited(ctx, func(ctx context.Context) error {
		var claimErr error

		a, claimErr = s.cfg.Claimer.Claim(ctx, job.ClaimRequest{
			Owner: s.cfg.Owner, Kinds: []durable.Kind{job.KindWriteBack}, MaxVersions: nil, Lease: lease, Labels: nil,
		})

		return claimErr
	})
	if err != nil {
		return fmt.Errorf("claim a write-back: %w", err)
	}

	r := &run{
		s: s, job: &a.Job, claim: a.Claim, host: nil, change: nil, begun: false, canceled: false,
		unrecorded: a.Job.Intent != nil || missesClaim(&a), late: false, reopened: false,
		sent: false, unclear: false,
	}
	r.late = r.inFlight()

	return r.end(ctx, r.guarded(ctx))
}

// guarded makes the delivery and turns a panic into an error, so that a file of
// a repository cannot stop the server. It logs the stack and not the value of
// the panic, which can hold text of the file.
func (r *run) guarded(ctx context.Context) (err error) {
	defer func() {
		if v := recover(); v != nil {
			r.s.cfg.Logger.ErrorContext(ctx, "write-back panicked", slog.String("job", string(r.job.ID)),
				slog.String("stack", string(debug.Stack())))

			err = errPanic
		}
	}()

	return r.deliver(ctx)
}
