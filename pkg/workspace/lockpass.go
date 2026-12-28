package workspace

import (
	"context"
	"time"

	"opendustpan.org/opendustpan/internal/jobattempt"
	"opendustpan.org/opendustpan/pkg/identity"
)

type (
	lockPassKey  struct{}
	jobKey       struct{}
	lockTokenKey struct{}
)

// WithJob returns a context that names the job whose job token made the
// request. Create reads it to decide whether a manual lock of the namespace
// applies to the request, and each state write reads it to ask whether the job
// may write. An ID that no job has, as the adapter gives for a principal that is
// no valid job token, refuses each write.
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

// WithLockToken returns a context that names the stored access token that
// makes the lock request. LockForJobInCollection records it on the lock, and
// the TFE declare compares it with the token of the caller. A request with
// no stored token passes the empty string.
func WithLockToken(ctx context.Context, tokenID string) context.Context {
	return context.WithValue(ctx, lockTokenKey{}, tokenID)
}

// LockTokenFrom returns the token that WithLockToken set, or the empty string.
func LockTokenFrom(ctx context.Context) string {
	if id, ok := ctx.Value(lockTokenKey{}).(string); ok {
		return id
	}

	return ""
}

// originFrom returns the origin of the state write that the request in ctx
// makes: the job whose job token made it, with its attempt. The commit stays empty, because
// OpenTofu reports none: a job write takes it from the spec of the job when
// the store publishes the version. A request with another credential gives an
// empty origin.
func originFrom(ctx context.Context) identity.StateOrigin {
	return identity.StateOrigin{Job: JobFrom(ctx), Commit: ""}
}

// attemptFrom returns the attempt that the authentication of the job token bound to
// the request in ctx, or no attempt. checkJobWrite refuses the write of a job with no
// attempt. A version with no attempt never counts as the own version of a later
// upload, so a lost check does not hide the change of another writer.
func attemptFrom(ctx context.Context) identity.JobAttempt {
	attempt, err := jobattempt.Of(ctx, JobFrom(ctx))
	if err != nil {
		return identity.StoredJobAttempt("")
	}

	return attempt
}

// WithLockPass returns a context for Store.CreateWorkspace. startedAt is when
// the phase of the job of the request started, or the zero time for a request
// with no job. The store refuses the create while a manual lock covers the
// namespace, unless startedAt is not zero and is before the start of the lock:
// the phase of a job runs to its end, as it does for the lock request of the
// job. A store that keeps no manual locks ignores it.
func WithLockPass(ctx context.Context, startedAt time.Time) context.Context {
	return context.WithValue(ctx, lockPassKey{}, startedAt)
}

// LockPassFrom returns the time that WithLockPass set, or the zero time, which
// passes no lock. A store calls it in the transaction of CreateWorkspace.
func LockPassFrom(ctx context.Context) time.Time {
	if at, ok := ctx.Value(lockPassKey{}).(time.Time); ok {
		return at
	}

	return time.Time{}
}

// lockCallerFrom returns the token that WithLockToken set and whether the
// request named its token at all. A request that did not (the HTTP backend)
// releases a lock by its holder alone, as before.
func lockCallerFrom(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(lockTokenKey{}).(string)

	return id, ok
}
