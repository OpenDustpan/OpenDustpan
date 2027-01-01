package stack

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
)

// ErrJobWrite reports a job that may not write the stack: a mutating update, a
// cancel, tag change or encryption, or that may not use the lease of its update. It wraps
// identity.ErrJobTokenWrite.
//
// Code rule: docs/reference/code-rules.md lists it.
var ErrJobWrite = fmt.Errorf("%w: the job may not write the stack", identity.ErrJobTokenWrite)

// jobWrites is the job model of a write to a stack. The services ask it before
// the start of each mutating update, before each cancel that names a job, and with each
// use of the lease of an update that a job started.
type jobWrites interface {
	// CheckStateWrite returns nil when the job jobID holds the stack id and its
	// current phase passed the apply decision. It returns an error that wraps
	// identity.ErrDenied for each other job, for a job that ended, for a job
	// that does not exist and for an empty ID. Any other error means that the
	// answer is not known, and it refuses the write too.
	CheckStateWrite(ctx context.Context, jobID string, id ID) error
	// CheckLease returns nil when the job jobID holds the stack id and its credentials
	// did not end. They end with the job, and a time after its cancel. The errors are
	// the ones of CheckStateWrite.
	CheckLease(ctx context.Context, jobID string, id ID) error
	// CheckEncrypt returns nil when the job jobID may encrypt a value for the stack id:
	// CheckStateWrite accepts it, and after a cancel of the job a step of its apply
	// phase also still runs. The errors are the ones of CheckStateWrite.
	CheckEncrypt(ctx context.Context, jobID string, id ID) error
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
	return askJob(ctx, jobs, stacks, jobQuestion{ref: ref, jobID: jobID, check: jobWrites.CheckStateWrite})
}

// refuseJobLease returns an error that matches ErrJobWrite when the job that started the
// update u may not use its lease, and nil when no job started it. A lease needs no job
// token, so without this check a job that ended or that a user canceled could write until
// its lease ends, and renew it. An update that changes the stack also needs the apply
// decision.
//
// Defense in depth: the end of a job stops its process too. This check does not rely on
// that, or on the end of the job token.
func refuseJobLease(ctx context.Context, jobs jobWrites, stacks CheckpointStacks, u Update) error {
	q := jobQuestion{ref: u.Ref, jobID: u.JobID, check: jobWrites.CheckLease}
	if u.Mutates() {
		q.check = jobWrites.CheckStateWrite
	}

	return askJob(ctx, jobs, stacks, q)
}

// jobQuestion is a question about the job jobID and the stack ref. check is the method
// of the port that answers it.
type jobQuestion struct {
	ref   Ref
	jobID string
	check func(jobWrites, context.Context, string, ID) error
}

// askJob asks the port jobs the question q. A question about no job passes.
func askJob(ctx context.Context, jobs jobWrites, stacks CheckpointStacks, q jobQuestion) error {
	if q.jobID == "" {
		return nil
	}

	if jobs == nil {
		return fmt.Errorf("%w: the service cannot read the job", ErrJobWrite)
	}

	st, err := stacks.GetStack(ctx, q.ref)
	if err != nil {
		return fmt.Errorf("read stack %s: %w", q.ref, err)
	}

	return jobAnswer(q.check(jobs, ctx, q.jobID, st.ID))
}

// CheckEncrypt returns an error that matches ErrJobWrite when the job of WithJob may not
// encrypt a value for the stack id, and nil when ctx names no job. An adapter asks it after
// it read the values and before it encrypts them, because a body can take longer than the
// time that a canceled job has.
//
// Defense in depth: the rule of canceling jobs refuses the action before the body. This
// check does not rely on that rule or on the rule of job tokens, and it compares the
// stable ID of the stack.
func (s *Updates) CheckEncrypt(ctx context.Context, id ID) error {
	jobID := JobFrom(ctx)
	if jobID == "" {
		return nil
	}

	if s.jobWrites == nil {
		return fmt.Errorf("%w: the service cannot read the job", ErrJobWrite)
	}

	return jobAnswer(s.jobWrites.CheckEncrypt(ctx, jobID, id))
}

// jobAnswer returns the error of the service for the answer err of the port.
func jobAnswer(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, identity.ErrDenied):
		return fmt.Errorf("%w: %w", ErrJobWrite, err)
	default:
		return fmt.Errorf("read the job of the stack write: %w", err)
	}
}
