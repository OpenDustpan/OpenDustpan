package dustpan

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// jobClaimReader reads a job by its ID. The job store meets it.
type jobClaimReader interface {
	Get(ctx context.Context, id job.ID) (job.Job, error)
}

// jobClaimSubjects gives the Subject of a principal like its inner source,
// and for a job token it also sets the job claim, read from the job record on
// each call. A phase that changed after the last call gives its new claim.
type jobClaimSubjects struct {
	inner gate.SubjectSource
	jobs  jobClaimReader
}

// newJobClaimSubjects returns the subject source that adds the job claim of a
// job token to the subjects of inner. It is the only way to build one.
func newJobClaimSubjects(jobs jobClaimReader, inner gate.SubjectSource) jobClaimSubjects {
	return jobClaimSubjects{inner: inner, jobs: jobs}
}

// Subject implements gate.SubjectSource.
func (s jobClaimSubjects) Subject(ctx context.Context, p identity.Principal) (gate.Subject, error) {
	// Defense in depth: the state guard builder always sets the inner source, and
	// this check stays so that a zero value cannot panic or allow a write. It does
	// not rely on the builder.
	if s.inner == nil {
		return gate.Subject{}, fmt.Errorf("%w: the job claim source has no inner source", identity.ErrDenied)
	}

	subject, err := s.inner.Subject(ctx, p)
	if err != nil {
		return gate.Subject{}, err
	}

	if subject.Credential != gate.CredentialJobToken {
		return subject, nil
	}

	claim, err := s.claim(ctx, p.JobID)
	if err != nil {
		return gate.Subject{}, err
	}

	subject.Job = claim

	return subject, nil
}

// claim reads the job with the ID id and returns its claim. A job that does
// not resolve, an empty ID and a terminal job are denied.
func (s jobClaimSubjects) claim(ctx context.Context, id string) (*gate.JobClaim, error) {
	// A server with no job store issues no job claim: it fails closed.
	if s.jobs == nil {
		return nil, fmt.Errorf("%w: the server has no job store to read the job token", identity.ErrDenied)
	}
	// Defense in depth: the job token service gives each job token principal the
	// job ID of its token, and the job store finds no job with an empty ID. This
	// check stays so that a principal with no job ID never reaches the store. It
	// does not rely on the token service or on the store.
	if strings.TrimSpace(id) == "" {
		return nil, fmt.Errorf("%w: the job token names no job", identity.ErrDenied)
	}

	j, err := s.jobs.Get(ctx, job.ID(id))
	if errors.Is(err, job.ErrNotFound) {
		return nil, fmt.Errorf("%w: job %q of the job token does not exist", identity.ErrDenied, id)
	}

	if err != nil {
		return nil, fmt.Errorf("job %q: %w", id, err)
	}

	// Defense in depth: the token liveness check of the job token service stops a
	// job that does not hold its unit too. This check does not rely on it. Only
	// a state that holds the unit gets a claim, and an unknown state is denied.
	if !j.State.HoldsUnit() {
		return nil, fmt.Errorf("%w: job %q is %s and takes no state write", identity.ErrDenied, id, j.State)
	}

	if j.Current < 0 || j.Current >= len(j.Phases) {
		return nil, fmt.Errorf("%w: job %q has no phase at index %d", identity.ErrDenied, id, j.Current)
	}

	return &gate.JobClaim{
		Job:          string(j.ID),
		Phase:        string(j.Phases[j.Current].Kind),
		PassedApply:  j.PassedApply(),
		Units:        []identity.Object{j.Spec.Unit},
		Ref:          j.Spec.Location.Ref,
		RefProtected: j.Spec.RefProtected,
		EventSource:  string(j.Source),
	}, nil
}

// jobStateWrites answers for the workspace service whether a job may write the
// state of a workspace. It reads the job record on each call.
type jobStateWrites struct {
	claims jobClaimSubjects
}

// CheckStateWrite implements the job port of the workspace service. It compares
// the stable ID of the unit of the job, never its name.
func (w jobStateWrites) CheckStateWrite(ctx context.Context, jobID string, id workspace.ID) error {
	return w.claims.checkStateWrite(ctx, jobID, workspace.InventoryTool, id.String())
}

// jobStackWrites answers for the update service whether a job may write the
// state of a stack. It reads the job record on each call.
type jobStackWrites struct {
	claims jobClaimSubjects
}

// CheckStateWrite implements the job port of the stack services. It compares the
// stable ID of the unit of the job, never its name.
func (w jobStackWrites) CheckStateWrite(ctx context.Context, jobID string, id stack.ID) error {
	return w.claims.checkStateWrite(ctx, jobID, stack.InventoryTool, id.String())
}

// checkStateWrite returns nil when the job jobID holds the unit of tool with
// the stable ID unitID and its current phase passed the apply decision.
func (s jobClaimSubjects) checkStateWrite(ctx context.Context, jobID, tool, unitID string) error {
	claim, err := s.claim(ctx, jobID)
	if err != nil {
		return err
	}

	holds := unitID != "" && slices.ContainsFunc(claim.Units, func(u identity.Object) bool {
		return u.Tool() == tool && u.UnitID() == unitID
	})
	if !holds {
		return fmt.Errorf("%w: job %s does not hold the %s unit %s", identity.ErrDenied, claim.Job, tool, unitID)
	}

	if !claim.PassedApply {
		return fmt.Errorf(
			"%w: phase %s of job %s did not pass change.apply",
			identity.ErrDenied,
			claim.Phase,
			claim.Job,
		)
	}

	return nil
}

// applyJobs answers for the claim registry whether a job can register an apply
// claim. It reads the job record on each call.
type applyJobs struct {
	jobs jobClaimReader
}

// CheckApplyJob is the check of a workspace.ClaimRegistryConfig. It compares the stable ID of the
// unit of the job, never its name.
func (a applyJobs) CheckApplyJob(ctx context.Context, jobID string, id workspace.ID) error {
	j, err := a.jobs.Get(ctx, job.ID(jobID))
	if errors.Is(err, job.ErrNotFound) {
		return fmt.Errorf("%w: job %q does not exist", identity.ErrDenied, jobID)
	}

	if err != nil {
		return fmt.Errorf("read job %q: %w", jobID, err)
	}

	// Defense in depth: the job token service refuses the token of a job that
	// ended and binds the token to the unit. These checks do not rely on it.
	if !j.State.HoldsUnit() {
		return fmt.Errorf("%w: job %q is %s", identity.ErrDenied, jobID, j.State)
	}

	if j.Spec.Unit.Tool() != workspace.InventoryTool || id == "" || j.Spec.Unit.UnitID() != id.String() {
		return fmt.Errorf("%w: job %q does not hold the workspace %s", identity.ErrDenied, jobID, id)
	}

	if !j.HasApplyPhase() {
		return workspace.ErrClaimNoApply
	}

	return nil
}
