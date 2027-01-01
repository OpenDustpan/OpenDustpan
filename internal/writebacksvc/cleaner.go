package writebacksvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const (
	// CleanupAttempts is the most failed tries of one cleanup. The runner of
	// job.KindAbandon must have the same limit.
	CleanupAttempts = 12
	// CleanupMaxBackoff is the longest wait between two tries. With
	// CleanupBackoff and CleanupAttempts, the tries last longer than an hour,
	// which is the longest wait that a Git host gives after too many calls.
	CleanupMaxBackoff = time.Hour
	// CleanupBackoff is the wait after the first failed try. It doubles.
	CleanupBackoff = 5 * time.Second
	// CleanupVersion is the version of the steps of the cleanup.
	CleanupVersion = 1

	// settleTime is the time after the end of a job in which a call of its
	// executor can still land on the Git host. It is longer than one call of an
	// executor.
	settleTime = 2 * time.Minute
	// lookTimeout ends one look at the Git host.
	lookTimeout = 5 * time.Minute
	// clockSkew is how much earlier than the first claim the search for the
	// commit starts, because the clock of the Git host can be behind.
	clockSkew = 10 * time.Minute
	// commentMarker names the comment of the cleanup, so that a second try edits
	// it and writes no second one.
	commentMarker = "write-back-cleanup"
)

// The names of the two durable steps.
const (
	stepFirstLook  = "clean-up"
	stepSecondLook = "look-again"
)

// ErrConfig reports a configuration with a missing dependency.
var ErrConfig = errors.New("the write-back service is not configured")

// CleanupHost is the part of a forge connection that the cleanup uses.
type CleanupHost interface {
	Head(ctx context.Context, repo, ref string) (forge.Commit, error)
	FindCommit(ctx context.Context, repo, ref string, d forge.Delivery, since time.Time) (forge.Commit, error)
	FindReview(ctx context.Context, repo, branch, target string) (got forge.Review, own bool, err error)
	UpsertComment(ctx context.Context, repo, reviewID string, req forge.CommentRequest) (forge.Comment, error)
	CloseReview(ctx context.Context, repo, id string) error
	DeleteBranch(ctx context.Context, repo, branch, head string) error
}

// OpenCleanupHost opens the forge connection id of a namespace. e is the entry
// for the audit of a refusal.
type OpenCleanupHost func(ctx context.Context, e audit.Entry, ns namespace.Name, id string) (CleanupHost, error)

// CleanupJobs is the part of job.Store that the cleanup uses.
type CleanupJobs interface {
	Get(ctx context.Context, id job.ID) (job.Job, error)
	SetCleanup(ctx context.Context, id job.ID, c job.Cleanup, fence namespace.Fence, e []audit.Entry) error
}

// CleanerConfig holds the dependencies of a Cleaner. Each field without a
// default is required.
type CleanerConfig struct {
	Jobs       CleanupJobs
	Namespaces job.NamespaceReader
	OpenHost   OpenCleanupHost
	// Ready returns an error when the installation takes no writes:
	// maintenance.ErrInMaintenance in maintenance mode. The cleanup
	// asks before each look, so that it changes nothing on the Git host that it
	// cannot record.
	Ready func(ctx context.Context) error
	// Audit takes the entry of a look that failed and that changes no job.
	Audit job.DenialAuditor
	// Principal is the identity that the cleanup acts as, and Authorizer
	// decides, before each look, whether it may do identity.ActionJobCleanUp on
	// the unit of the job.
	Principal  identity.Principal
	Authorizer identity.Authorizer
	// Now is the clock. Nil takes time.Now.
	Now func() time.Time
	// Wait waits for d, or returns the error of ctx. Nil takes a timer.
	Wait func(ctx context.Context, d time.Duration) error
	// Logger is required.
	Logger *slog.Logger
}

// Cleaner runs the operation job.KindAbandon. It closes the open review request
// of a write-back job that ended without success, with a comment, and deletes
// its branch. It acts only on the branch in the intent of the job, only for the
// commit that carries the proof of the job, and never on a head that a person
// pushed.
type Cleaner struct {
	cfg CleanerConfig
}

// NewCleaner returns the cleaner. It returns ErrConfig when a dependency is
// missing.
func NewCleaner(cfg CleanerConfig) (*Cleaner, error) {
	if cfg.Jobs == nil || cfg.Namespaces == nil || cfg.OpenHost == nil || cfg.Ready == nil ||
		cfg.Audit == nil || cfg.Principal.Subject == "" ||
		cfg.Authorizer == nil || cfg.Logger == nil {
		return nil, fmt.Errorf("%w: a dependency of the cleanup is missing", ErrConfig)
	}

	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	if cfg.Wait == nil {
		cfg.Wait = wait
	}

	return &Cleaner{cfg: cfg}, nil
}

func wait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()

	select {
	case <-ctx.Done():
		return fmt.Errorf("wait: %w", ctx.Err())
	case <-t.C:
		return nil
	}
}

// Kind returns the durable kind of the cleanup. The second step looks again
// after settleTime when the job has no record of its delivery.
func (c *Cleaner) Kind() durable.KindSpec {
	return durable.KindSpec{
		Kind: job.KindAbandon, Version: CleanupVersion, MinVersion: CleanupVersion,
		Steps: []durable.Step{
			{Name: stepFirstLook, Run: func(ctx context.Context, sc durable.StepContext) ([]byte, error) {
				return nil, c.firstLook(ctx, &sc.Operation)
			}},
			{Name: stepSecondLook, Run: func(ctx context.Context, sc durable.StepContext) ([]byte, error) {
				return nil, c.secondLook(ctx, &sc.Operation)
			}},
		},
		EndStuck: c.endStuck,
	}
}

// endStuck records the same uncertainty as a last failed look without
// contacting the Git host. A retry after a lost answer finds the result
// already recorded. The runner records the failure of the operation.
func (c *Cleaner) endStuck(ctx context.Context, sc durable.StepContext, cause error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("end the cleanup: %w", err)
	}

	j, needed, err := c.target(ctx, &sc.Operation)
	if err != nil || !needed {
		return err
	}

	if j.Cleanup != nil && (j.Cleanup.State == job.CleanupDeleted || j.Cleanup.State == job.CleanupKept) {
		return nil
	}

	fence, err := c.fenceOf(ctx, &j)
	if err != nil {
		return err
	}

	if err := c.cfg.Ready(ctx); err != nil {
		return fmt.Errorf("ask for the state of the installation: %w", err)
	}

	l := &look{c: c, job: &j, fence: fence, host: nil, reopened: false}

	return l.gaveUp(ctx, cause)
}

func (c *Cleaner) firstLook(ctx context.Context, op *durable.Operation) error {
	j, needed, err := c.target(ctx, op)
	if err != nil || !needed {
		return err
	}

	return c.look(ctx, op, &j)
}

// secondLook looks again when the job has no record of its delivery: a call of
// its executor can land after the first look.
func (c *Cleaner) secondLook(ctx context.Context, op *durable.Operation) error {
	j, needed, err := c.target(ctx, op)
	if err != nil || !needed || j.Delivery != nil {
		return err
	}

	if settleErr := c.settle(ctx, &j); settleErr != nil {
		return settleErr
	}

	return c.look(ctx, op, &j)
}

// target returns the job of the operation op, and whether it needs a cleanup.
func (c *Cleaner) target(ctx context.Context, op *durable.Operation) (job.Job, bool, error) {
	id, ok := job.AbandonedJob(op.Key)
	if !ok {
		var none job.Job

		return none, false, durable.Permanent(fmt.Errorf("%w: the operation %s names no job", job.ErrInvalid, op.ID))
	}

	j, err := c.cfg.Jobs.Get(ctx, id)
	if err != nil {
		return j, false, fmt.Errorf("read the job of a cleanup: %w", err)
	}

	// Defense in depth: the store starts the operation only for such a job, and
	// Store.SetCleanup refuses a different one. This check stays so that an
	// operation with a wrong job, or of a direct push, never calls the Git host.
	// With no intent, the job has no record of a branch, and the cleanup never
	// guesses one. The key of the operation names the end of the job, so an
	// operation of an earlier end, from before a restore, leaves the work to the
	// operation of the last end.
	return j, j.NeedsAbandon() && j.Intent != nil && op.Key == job.AbandonKey(j.ID, j.StateChangedAt), nil
}

func (c *Cleaner) look(ctx context.Context, op *durable.Operation, j *job.Job) error {
	fence, err := c.fenceOf(ctx, j)
	if err != nil {
		return err
	}

	l := &look{c: c, job: j, fence: fence, host: nil, reopened: false}
	lookCtx, cancel := context.WithTimeout(ctx, lookTimeout)
	err = l.run(lookCtx)

	cancel()

	// Maintenance mode only delays the cleanup: the runner counts no try, so
	// the cleanup records no end.
	if err == nil || ctx.Err() != nil || errors.Is(err, maintenance.ErrInMaintenance) {
		return err
	}

	c.cfg.Logger.WarnContext(ctx, "write-back cleanup failed", slog.String("job", string(j.ID)),
		slog.String("error", durable.ErrorClass(err)))

	if op.Failures+1 < CleanupAttempts {
		return err
	}

	return errors.Join(err, l.gaveUp(ctx, err))
}

// settle waits until no call of the executor of j can still land.
func (c *Cleaner) settle(ctx context.Context, j *job.Job) error {
	left := min(j.StateChangedAt.Add(settleTime).Sub(c.cfg.Now()), settleTime)
	if left <= 0 {
		return nil
	}

	return c.cfg.Wait(ctx, left)
}

func (c *Cleaner) fenceOf(ctx context.Context, j *job.Job) (namespace.Fence, error) {
	ns, err := c.cfg.Namespaces.GetNamespace(ctx, j.Spec.Unit.Namespace())
	if err != nil {
		return namespace.Fence{}, fmt.Errorf("read the namespace of a cleanup: %w", err)
	}

	return ns.Fence(), nil
}
