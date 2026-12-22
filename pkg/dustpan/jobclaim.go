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
	j, err := s.read(ctx, id)
	if err != nil {
		return nil, err
	}

	return jobClaimOf(j)
}

// read returns the job with the ID id when it holds its unit. A job that does not
// resolve, an empty ID and a job that does not hold its unit are denied.
func (s jobClaimSubjects) read(ctx context.Context, id string) (*job.Job, error) {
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

	return &j, nil
}

// jobClaimOf returns the claim of the job j. A job with no current phase is denied.
func jobClaimOf(j *job.Job) (*gate.JobClaim, error) {
	if j.Current < 0 || j.Current >= len(j.Phases) {
		return nil, fmt.Errorf("%w: job %q has no phase at index %d", identity.ErrDenied, j.ID, j.Current)
	}

	// A phase passed change.apply when it is the apply phase or a phase after it.
	// A job with no apply phase passes nothing, so it writes only its plan lock.
	passedApply := false
	for i := range j.Phases {
		if j.Phases[i].Kind == job.PhaseApply && j.Current >= i {
			passedApply = true
		}
	}

	return &gate.JobClaim{
		Job:          string(j.ID),
		Phase:        string(j.Phases[j.Current].Kind),
		PassedApply:  passedApply,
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

var _ workspace.JobWrites = jobStateWrites{claims: jobClaimSubjects{inner: nil, jobs: nil}}

// CheckStateWrite implements workspace.JobWrites. It compares the stable ID of
// the unit of the job, never its name.
func (w jobStateWrites) CheckStateWrite(ctx context.Context, jobID string, id workspace.ID) error {
	claim, err := w.claims.claim(ctx, jobID)
	if err != nil {
		return err
	}

	if holdErr := holdsWorkspace(claim, id); holdErr != nil {
		return holdErr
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

// CheckLock implements workspace.JobWrites. A canceling job takes no lock: it only
// writes the state under the lock that it has, and releases it.
func (w jobStateWrites) CheckLock(ctx context.Context, jobID string, id workspace.ID) error {
	j, err := w.claims.read(ctx, jobID)
	if err != nil {
		return err
	}

	claim, err := jobClaimOf(j)
	if err != nil {
		return err
	}

	if holdErr := holdsWorkspace(claim, id); holdErr != nil {
		return holdErr
	}

	if j.State == job.StateCanceling {
		return fmt.Errorf("%w: job %s is canceling and takes no lock", identity.ErrDenied, claim.Job)
	}

	return nil
}

// holdsWorkspace returns an error that wraps identity.ErrDenied unless a unit of
// claim is the workspace id. It compares the stable ID, never the name.
func holdsWorkspace(claim *gate.JobClaim, id workspace.ID) error {
	holds := id != "" && slices.ContainsFunc(claim.Units, func(u identity.Object) bool {
		return u.Tool() == workspace.InventoryTool && u.UnitID() == id.String()
	})
	if !holds {
		return fmt.Errorf("%w: job %s does not hold the workspace %s", identity.ErrDenied, claim.Job, id)
	}

	return nil
}
