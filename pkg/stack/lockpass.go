package stack

import (
	"context"
	"time"
)

type lockPassKey struct{}

// WithLockPass returns a context for UpdateStore.StartUpdate. startedAt is when
// the phase of the job of the request started, or the zero time for a request
// with no job. The store refuses the start of a mutating update while a manual
// lock covers the stack, unless startedAt is not zero and is before the start
// of the lock: the phase of a job runs to its end. A store that keeps no manual
// locks ignores it.
func WithLockPass(ctx context.Context, startedAt time.Time) context.Context {
	return context.WithValue(ctx, lockPassKey{}, startedAt)
}

// LockPassFrom returns the time that WithLockPass set, or the zero time, which
// passes no lock. A store calls it in the transaction of StartUpdate.
func LockPassFrom(ctx context.Context) time.Time {
	if at, ok := ctx.Value(lockPassKey{}).(time.Time); ok {
		return at
	}

	return time.Time{}
}
