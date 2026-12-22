package identity

import (
	"context"
	"errors"
	"fmt"
)

// ErrJobCanceling reports a job token of a job that a user canceled, on a request
// that is not the last state write or the unlock. It wraps ErrDenied, so each
// adapter answers 403.
//
// Code rule: the job token of a canceled job can only write the last state and release
// the lock, whatever grants the person who started the job holds.
var ErrJobCanceling = fmt.Errorf("%w: the job is canceling", ErrDenied)

// JobCancels answers whether a job is canceling, by the job ID of its job token.
type JobCancels interface {
	// Canceling reports whether a cancel of the job jobID waits for the end of
	// its process. It returns an error that wraps ErrJobNotFound for a job that
	// does not exist, and another error for a store that cannot answer.
	Canceling(ctx context.Context, jobID string) (bool, error)
}

// lastWriteKey is the context key of LastWrite.
type lastWriteKey struct{}

// WithLastWrite returns a context for a request that writes state under a lock
// that the caller holds, or that releases such a lock. A canceling job may do
// these two things and nothing else. The route table of an adapter says which
// routes they are. The service of the route still checks the lock.
func WithLastWrite(ctx context.Context) context.Context {
	return context.WithValue(ctx, lastWriteKey{}, true)
}

// isLastWrite reports whether ctx comes from WithLastWrite.
func isLastWrite(ctx context.Context) bool {
	marked, ok := ctx.Value(lastWriteKey{}).(bool)

	return ok && marked
}

// CancelingJobRule ends what the job token of a canceling job can do. After a
// cancel the token writes the last state of its unit and releases its lock, so
// that no resource is left out of the state. Every other action is refused at
// once: a read, a new lock, a secret, an output of another unit and a claim. The
// rule asks Next for the rest, and for every other principal.
//
// The rule fails closed: with no port, or with a port that cannot answer, it
// refuses each action of a job token.
type CancelingJobRule struct {
	Next Authorizer
	// Jobs answers whether the job of a job token is canceling.
	Jobs JobCancels
}

var _ Authorizer = CancelingJobRule{Next: nil, Jobs: nil}

// Authorize implements Authorizer.
func (r CancelingJobRule) Authorize(ctx context.Context, p Principal, action Action, obj Object) error {
	canceling, err := r.canceling(ctx, p)
	if err != nil {
		return err
	}

	if canceling && (action != ActionUnitWrite || !isLastWrite(ctx)) {
		return fmt.Errorf("%w: %w", ErrJobCanceling, &DeniedError{Subject: p.Subject, Action: action, Object: obj})
	}

	return r.Next.Authorize(ctx, p, action, obj)
}

// ListObjects gives a canceling job nothing, and asks Next for every other
// principal.
func (r CancelingJobRule) ListObjects(ctx context.Context, p Principal, action Action) (Scope, error) {
	canceling, err := r.canceling(ctx, p)
	if err != nil {
		return emptyScope(), fmt.Errorf("list objects: %w", err)
	}

	if canceling {
		return emptyScope(), nil
	}

	return r.Next.ListObjects(ctx, p, action)
}

// ScopeExact reports whether the scope of Next is exact. The rule only makes the
// scope empty.
func (r CancelingJobRule) ScopeExact() bool {
	return HasExactScope(r.Next)
}

// canceling reports whether p is the job token of a canceling job. A job that does
// not exist is not canceling: Next refuses its token.
func (r CancelingJobRule) canceling(ctx context.Context, p Principal) (bool, error) {
	if !claimsJobToken(p) || p.JobID == "" {
		return false, nil
	}

	if r.Jobs == nil {
		return false, errNoJobCancels
	}

	canceling, err := r.Jobs.Canceling(ctx, p.JobID)

	switch {
	case errors.Is(err, ErrJobNotFound):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read the cancel of the job of the job token: %w", err)
	default:
		return canceling, nil
	}
}

// errNoJobCancels reports a rule of canceling jobs with no port.
var errNoJobCancels = errors.New("identity: the rule of canceling jobs has no job port")
