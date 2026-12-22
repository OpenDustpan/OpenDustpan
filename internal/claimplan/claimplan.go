// Package claimplan reads the stored plan of a runner job for its apply claim.
package claimplan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"opendustpan.org/opendustpan/internal/tofuplan"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// toolOpenTofu is the tool of the units that this package reads.
const toolOpenTofu = "opentofu"

// ErrMissingDependency reports a New call without a required port.
var ErrMissingDependency = errors.New("claimplan: a required dependency is missing")

// ErrUnproven reports a job whose stored plan does not prove what an apply claim
// asks: the job or its plan is missing, the job is on another workspace, or the
// plan cannot be read completely.
var ErrUnproven = errors.New("the stored plan of the job proves nothing")

// Jobs reads one job.
type Jobs interface {
	// Get returns the job with the ID id, or an error that matches
	// job.ErrNotFound.
	Get(ctx context.Context, id job.ID) (job.Job, error)
}

// Parts opens the parts of a stored plan. job.ArtifactReader implements it.
type Parts interface {
	// OpenPlanPart returns the plaintext of the part k of the plan, as
	// job.ArtifactReader does.
	OpenPlanPart(ctx context.Context, ns namespace.Name, plan string, k job.OutputKind) (io.ReadCloser, error)
}

// Reader reads the stored plan of a runner job for its apply claim, over the job
// store and the stored plans. The plan comes from the server and never from the
// register request. The runner of the job uploaded it, so the answer is as good
// as the readable plan of that runner: the server cannot compare the readable
// plan with the plan that the runner applies. An adapter of this port runs the
// conformance suite claimplantest.Run.
type Reader struct {
	jobs   Jobs
	parts  Parts
	logger *slog.Logger
}

// New returns a Reader. Both ports and the logger are required.
func New(jobs Jobs, parts Parts, logger *slog.Logger) (*Reader, error) {
	switch {
	case jobs == nil:
		return nil, fmt.Errorf("%w: jobs", ErrMissingDependency)
	case parts == nil:
		return nil, fmt.Errorf("%w: plan parts", ErrMissingDependency)
	case logger == nil:
		return nil, fmt.Errorf("%w: logger", ErrMissingDependency)
	}

	return &Reader{jobs: jobs, parts: parts, logger: logger}, nil
}

// ReadClaimPlan reads the newest stored plan of the job. It returns the ID of the
// plan, and whether the plan reads a data source, in any module. The job must be
// on the workspace ws of the namespace ns. A job that plans again gets another
// plan with another ID, so the answer holds for that plan only.
//
// It reports no data source only for a complete plan that holds managed
// resources alone. It returns an error that matches ErrUnproven for a job or a
// plan that is missing, belongs to another workspace or cannot be read
// completely, and an error that matches the error of ctx when ctx ended. With an
// error, the ID is the one of the plan that it could not read, or empty when it
// found no plan. An error of the job store itself matches
// namespace.ErrUnavailable: it says nothing about the plan, so the caller tries
// again. The caller treats every other error that is not the end of its context
// as a plan that reads a data source. The text of an error holds no value of the
// plan. The Reader logs why a plan proves nothing, so that an operator can tell
// a store that does not answer from a plan that the server cannot read.
func (r *Reader) ReadClaimPlan(
	ctx context.Context, ns namespace.Name, ws workspace.ID, jobID string,
) (string, bool, error) {
	plan, readsData, err := r.read(ctx, ns, ws, jobID)
	if err != nil {
		r.logger.WarnContext(ctx, "the stored plan of a job proves nothing for its claim",
			slog.String("job", jobID), slog.String("plan", plan), slog.String("error", err.Error()))
	}

	return plan, readsData, err
}

// read is ReadClaimPlan without the log.
func (r *Reader) read(
	ctx context.Context, ns namespace.Name, ws workspace.ID, jobID string,
) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, fmt.Errorf("read the plan of job %s: %w", jobID, err)
	}

	plan, err := r.newestPlan(ctx, ns, ws, jobID)
	if err != nil {
		return "", false, unproven(ctx, err)
	}

	rc, err := r.parts.OpenPlanPart(ctx, ns, plan, job.OutputPlanDisplay)
	if err != nil {
		return plan, false, unproven(ctx, fmt.Errorf("open plan %s: %w", plan, err))
	}

	found, err := tofuplan.ReadsDataSource(rc, tofuplan.MaxPlanBytes)

	// The reader checks the hash of the part at its end, so an error of the
	// close also leaves the plan unproven.
	if err = errors.Join(withoutPlanText(err), rc.Close()); err != nil {
		return plan, false, unproven(ctx, fmt.Errorf("read plan %s: %w", plan, err))
	}

	return plan, found, nil
}

// withoutPlanText returns the sentinel of a decoder error and drops its text.
// The decoder names the value that it refuses, and the runner chose that value,
// so the text of the plan never reaches a log or an answer through this
// package.
func withoutPlanText(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, tofuplan.ErrPlanTooLarge):
		return tofuplan.ErrPlanTooLarge
	default:
		return tofuplan.ErrPlanFormat
	}
}

// newestPlan returns the ID of the plan of the newest plan phase that the job
// reached. A newest plan phase with no plan is an error: an older plan is not
// the plan that the job applies.
func (r *Reader) newestPlan(ctx context.Context, ns namespace.Name, ws workspace.ID, jobID string) (string, error) {
	if jobID == "" || ws == "" {
		return "", fmt.Errorf("%w: the claim names no job or no workspace", ErrUnproven)
	}

	j, err := r.jobs.Get(ctx, job.ID(jobID))
	if err != nil && !errors.Is(err, job.ErrNotFound) && !errors.Is(err, job.ErrDamaged) {
		return "", fmt.Errorf("read job %s: %w: %w", jobID, namespace.ErrUnavailable, err)
	}

	if err != nil {
		return "", fmt.Errorf("read job %s: %w", jobID, err)
	}

	// Defense in depth: the route binds a job token to its job and its
	// workspace. This check does not rely on the route; it stays so that a new
	// caller never proves a claim with the plan of another workspace.
	unit := j.Spec.Unit
	if j.ID != job.ID(jobID) || unit.Tool() != toolOpenTofu || unit.Namespace() != ns || unit.UnitID() != string(ws) {
		return "", fmt.Errorf("%w: job %s is not a job of workspace %s", ErrUnproven, jobID, ws)
	}

	plan := j.NewestPlanID()
	if plan == "" {
		return "", fmt.Errorf("%w: job %s has no newest stored plan", ErrUnproven, jobID)
	}

	return plan, nil
}

// unproven returns err as an error that matches ErrUnproven,
// or as the end of ctx when ctx ended.
func unproven(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("%w: %w", ctxErr, err)
	}

	if errors.Is(err, ErrUnproven) || errors.Is(err, namespace.ErrUnavailable) {
		return err
	}

	return fmt.Errorf("%w: %w", ErrUnproven, err)
}
