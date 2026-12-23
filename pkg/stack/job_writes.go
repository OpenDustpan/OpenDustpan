package stack

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
)

// ErrJobWrite reports a job that may not write the stack: a mutating update, a
// cancel or any change of tags. It wraps identity.ErrJobTokenWrite.
var ErrJobWrite = fmt.Errorf("%w: the job may not write the stack", identity.ErrJobTokenWrite)

// jobWrites is the job model of a write to a stack. The services ask it before
// the start of each mutating update and before each cancel that names a job.
type jobWrites interface {
	// CheckStateWrite returns nil when the job jobID holds the stack id and its
	// current phase passed the apply decision. It returns an error that wraps
	// identity.ErrDenied for each other job, for a job that ended, for a job
	// that does not exist and for an empty ID. Any other error means that the
	// answer is not known, and it refuses the write too.
	CheckStateWrite(ctx context.Context, jobID string, id ID) error
}

// ErrJobNotOwn reports a job that starts or cancels an update that it did not
// make itself, and a job that restores an older state. It wraps ErrJobWrite.
// Code rule: docs/reference/code-rules.md lists it.
var ErrJobNotOwn = fmt.Errorf("%w: a job acts only on its own update", ErrJobWrite)

// refuseUpdateOfOther returns an error that matches ErrJobNotOwn when the job
// jobID did not make the update u, and nil when jobID is empty. The person who
// started the job and another job of this person are others too: a job token has
// the subject of this person, so CreatedBy cannot tell them apart.
func refuseUpdateOfOther(u *Update, jobID string) error {
	if jobID == "" || u.JobID == jobID {
		return nil
	}

	return fmt.Errorf("%w: update %s", ErrJobNotOwn, u.ID)
}

type jobKey struct{}

// WithJob returns a context that names the job whose job token made the
// request. UpdateTags and Cancel read it, and so does each start of a mutating update,
// also the start inside Import and Restore. An ID that no job has, as the adapter
// gives for a principal that is no valid job token, refuses each of them.
func WithJob(ctx context.Context, jobID string) context.Context {
	return context.WithValue(ctx, jobKey{}, jobID)
}

// JobFrom returns the job that WithJob set, or the empty string.
func JobFrom(ctx context.Context) string {
	if id, ok := ctx.Value(jobKey{}).(string); ok {
		return id
	}

	return ""
}

// refuseJobWrite returns an error that matches ErrJobWrite when the job jobID
// may not write the stack ref, and nil when jobID is empty. It refuses when the
// port jobs is nil, and it returns the fault of a port that cannot answer.
//
// Defense in depth: the adapter asks the state.write guard about the job too.
// This check does not rely on the guard, on the rule of job tokens or on a
// server that keeps gates, so an adapter that skips the guard cannot let a
// plan phase write the stack.
func refuseJobWrite(ctx context.Context, jobs jobWrites, stacks CheckpointStacks, ref Ref, jobID string) error {
	if jobID == "" {
		return nil
	}

	if jobs == nil {
		return fmt.Errorf("%w: the service cannot read the job", ErrJobWrite)
	}

	st, err := stacks.GetStack(ctx, ref)
	if err != nil {
		return fmt.Errorf("read stack %s: %w", ref, err)
	}

	err = jobs.CheckStateWrite(ctx, jobID, st.ID)

	switch {
	case err == nil:
		return nil
	case errors.Is(err, identity.ErrDenied):
		return fmt.Errorf("%w: %w", ErrJobWrite, err)
	default:
		return fmt.Errorf("read the job of the stack write: %w", err)
	}
}
