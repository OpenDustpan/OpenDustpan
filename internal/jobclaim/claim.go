// Package jobclaim carries a private check from bearer authentication to
// output readers without adding claim data to the public principal.
package jobclaim

import (
	"context"
	"slices"
	"sync/atomic"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

type (
	key   struct{}
	check func(context.Context, identity.Principal, *job.Job) bool
	slot  = atomic.Pointer[check]
)

// Capture prepares an output request before authentication. The middleware
// must defer a non-nil release so even a detached context loses the check on return.
func Capture(ctx context.Context, actions []identity.Action) (context.Context, func()) {
	if !slices.Contains(actions, identity.ActionUnitReadOutputs) {
		return ctx, nil
	}

	var s slot
	var closed check
	return context.WithValue(ctx, key{}, &s), func() { s.Store(&closed) }
}

// Bind installs the first successful job authentication for this request.
// Only the authenticator knows the original claim.
func Bind(ctx context.Context, verify func(context.Context, identity.Principal, *job.Job) bool) {
	if s, ok := ctx.Value(key{}).(*slot); ok {
		c := check(verify)
		s.CompareAndSwap(nil, &c)
	}
}

// Recheck verifies the authenticated claim against the consumer job just
// before use. Missing evidence and read failures deny access. The caller
// still checks sharing policy and records any refusal.
func Recheck(ctx context.Context, p identity.Principal, consumer *job.Job) bool {
	s, ok := ctx.Value(key{}).(*slot)
	if !ok || ctx.Err() != nil {
		return false
	}
	c := s.Load()
	return c != nil && *c != nil && (*c)(ctx, p, consumer) && ctx.Err() == nil && s.Load() == c
}
