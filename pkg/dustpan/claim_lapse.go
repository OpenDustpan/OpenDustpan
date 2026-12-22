package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// claimJobsPerPage bounds the jobs that one run reads in one namespace. The
// next run reads the jobs after the last one, so each job is read in turn.
const claimJobsPerPage = 200

// jobClaimReleaser lists the jobs that hold an accepted apply claim and ends
// the claims of one job. The claim registry is one.
type jobClaimReleaser interface {
	ClaimJobs(ctx context.Context, ns namespace.Name, after string, limit int) ([]string, error)
	ReleaseByJob(ctx context.Context, fence namespace.Fence, jobID, cause string, now time.Time) (int, error)
}

// lapsedClaims ends the apply claims of the runner jobs whose current phase
// holds no live durable claim. The apply claim of a runner job lives as long
// as the durable claim of its phase: when the runner stops, its lease
// expires or it gives the job back, and the job does not end, the apply claim
// ends here, with one audit entry for each claim.
type lapsedClaims struct {
	claims     jobClaimReleaser
	jobs       jobClaimReader
	operations sweepOperationReader
	now        func() time.Time
	logger     *slog.Logger

	mu sync.Mutex
	// after holds, for each namespace, the last job ID that the last run
	// read, or nothing when that run read the last page.
	after map[namespace.Name]string
}

// newLapsedClaims returns the step that ends lapsed job claims, or nil when the
// server has no job store or no durable store: then no runner job runs, and
// no claim of a runner job is registered.
func newLapsedClaims(cfg *settings, claims *workspace.ClaimRegistry) *lapsedClaims {
	if claims == nil || cfg.jobStore == nil || cfg.durableStore == nil {
		return nil
	}

	return &lapsedClaims{
		claims: claims, jobs: cfg.jobStore, operations: cfg.durableStore, now: clockOf(cfg), logger: cfg.logger,
		mu: sync.Mutex{}, after: map[namespace.Name]string{},
	}
}

// endIn reads one page of the jobs that hold an accepted claim in the
// namespace ns and ends the claims of each job whose run is not live, at most
// budget claims. It returns the count of claims it ended. A failed read of a
// job or of its operation keeps the claims of that job: the run cannot tell
// whether the job still runs, and the next run reads it again.
func (l *lapsedClaims) endIn(ctx context.Context, ns *namespace.Namespace, budget int) int {
	if budget < 1 {
		return 0
	}

	after := l.cursor(ns.Name)

	ids, err := l.claims.ClaimJobs(ctx, ns.Name, after, claimJobsPerPage)
	if err != nil {
		if !errors.Is(ctx.Err(), context.Canceled) {
			l.logger.WarnContext(ctx, "claim expiry could not list the jobs of the claims",
				slog.String("namespace", ns.Name.String()))
		}

		return 0
	}

	next := ""
	if len(ids) == claimJobsPerPage {
		next = ids[len(ids)-1]
	}

	l.setCursor(ns.Name, next)

	now := l.now()
	ended := 0

	for _, id := range ids {
		if ended >= budget {
			break
		}

		ended += l.endJob(ctx, ns, id, now)
	}

	return ended
}

// endJob ends the claims of the job id of the namespace ns when the run of
// the job is not live at the time now, and returns the count of claims it
// ended. A failed read or a failed end is logged with the namespace and the
// job, never with the error text, which may hold driver detail.
func (l *lapsedClaims) endJob(ctx context.Context, ns *namespace.Namespace, id string, now time.Time) int {
	cause, err := l.endCause(ctx, ns, id, now)
	if err != nil {
		l.warn(ctx, ns, id, warnReadRun)

		return 0
	}

	if cause == "" {
		return 0
	}

	n, err := l.claims.ReleaseByJob(ctx, ns.Fence(), id, cause, now)
	if err != nil {
		l.warn(ctx, ns, id, warnEndClaims)

		return 0
	}

	return n
}

// The failures that warn logs.
const (
	warnReadRun = iota
	warnEndClaims
)

// warn logs the failure what with the namespace ns and the job id, unless the
// run stops.
func (l *lapsedClaims) warn(ctx context.Context, ns *namespace.Namespace, id string, what int) {
	if errors.Is(ctx.Err(), context.Canceled) {
		return
	}

	attrs := []any{slog.String("namespace", ns.Name.String()), slog.String("job", id)}
	if what == warnReadRun {
		l.logger.WarnContext(ctx, "claim expiry could not read the run of a job", attrs...)

		return
	}

	l.logger.WarnContext(ctx, "claim expiry could not end the claims of a job", attrs...)
}

// endCause returns the cause for the end of the claims of the job id of the
// namespace ns at the time now, or the empty text when the run of the job is
// live. It returns an error when it cannot read the job or its operation.
func (l *lapsedClaims) endCause(
	ctx context.Context,
	ns *namespace.Namespace,
	id string,
	now time.Time,
) (string, error) {
	j, err := l.jobs.Get(ctx, job.ID(id))
	if errors.Is(err, job.ErrNotFound) {
		return workspace.ClaimEndedByJob, nil
	}

	if err != nil {
		return "", fmt.Errorf("read job %s: %w", id, err)
	}

	if j.State.Terminal() {
		// Defense in depth: the store of jobs ends the claims of a job in the
		// transaction that ends the job. This check stays so that a claim of
		// an ended job never stays, and it does not rely on that write.
		return workspace.ClaimEndedByJob, nil
	}

	// Defense in depth: the claim route binds the job of a claim to the job
	// token of the caller. This check stays so that a claim that names a job
	// of another namespace never counts as live, and it does not rely on
	// that route.
	if ns.ID != "" && j.NamespaceID != ns.ID {
		return workspace.ClaimEndedByLostRun, nil
	}

	live, err := phaseClaimLive(ctx, l.operations, &j, now)
	if err != nil {
		return "", err
	}

	if live {
		return "", nil
	}

	return workspace.ClaimEndedByLostRun, nil
}

// phaseClaimLive reports whether the current phase of the job j holds a live
// durable claim at the time now: the operation of the phase runs and its
// claim did not expire. A phase with no operation, an operation that the
// store does not know, and an operation that does not run hold no live claim.
func phaseClaimLive(ctx context.Context, ops sweepOperationReader, j *job.Job, now time.Time) (bool, error) {
	if j.Current < 0 || j.Current >= len(j.Phases) {
		return false, nil
	}

	opID := j.Phases[j.Current].Operation
	if opID == "" {
		return false, nil
	}

	op, err := ops.Get(ctx, durable.ID(opID))
	if errors.Is(err, durable.ErrNotFound) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("read the operation of job %s: %w", j.ID, err)
	}

	return op.State == durable.StateRunning && op.Claim.Owner != "" && now.Before(op.Claim.ExpiresAt), nil
}

// cursor returns the last job ID that the last run read in the namespace ns.
func (l *lapsedClaims) cursor(ns namespace.Name) string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.after[ns]
}

// setCursor stores the last job ID that this run read in the namespace ns, or
// removes it when the run read the last page.
func (l *lapsedClaims) setCursor(ns namespace.Name, after string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if after == "" {
		delete(l.after, ns)

		return
	}

	l.after[ns] = after
}
