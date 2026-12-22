// Package jobclaim carries a private check of the durable claim behind a job
// token from bearer authentication to output readers. The public principal
// gets no data of the claim.
package jobclaim

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// The errors of Recheck. Each one denies the read. Their texts are fixed, so
// no error carries a token, a digest or driver text.
var (
	// ErrNotBound means that no job token authenticated this request, that the
	// route reads no outputs, or that the request ended.
	ErrNotBound = errors.New("the request has no job token with a durable claim to check")
	// ErrChanged means that the claim, the job or the caller is not the one
	// that authenticated.
	ErrChanged = errors.New("the durable claim of the job token changed")
	// ErrUnavailable means that the check could not complete.
	ErrUnavailable = errors.New("the check of the durable claim could not complete")
)

// Verify compares the claim that authenticated with the caller and the
// consumer job. It returns nil, ErrChanged or ErrUnavailable.
type Verify func(ctx context.Context, p identity.Principal, consumer *job.Job) error

type (
	requestKey struct{}
	scopeKey   struct{}

	// request holds the check of the first job token of one request.
	request struct{ verify atomic.Pointer[Verify] }

	// scope lets the reader of one output route use the check of its request.
	scope struct {
		req    *request
		closed atomic.Bool
	}
)

// WithRequest prepares ctx to hold the check of one request. The server calls
// it before the first authentication. The authenticator can remember its
// answer for the later steps of the request, so a holder that a route makes
// is too late.
func WithRequest(ctx context.Context) context.Context {
	return context.WithValue(ctx, requestKey{}, new(request))
}

// Capture opens the check for a route that reads outputs. It makes the holder
// of the request when the server made none. The middleware must defer a
// non-nil release so even a detached context loses the check on return.
func Capture(ctx context.Context, actions []identity.Action) (context.Context, func()) {
	if !slices.Contains(actions, identity.ActionUnitReadOutputs) {
		return ctx, nil
	}

	req, ok := ctx.Value(requestKey{}).(*request)
	if !ok {
		req = new(request)
		ctx = context.WithValue(ctx, requestKey{}, req)
	}

	s := new(scope)
	s.req = req

	return context.WithValue(ctx, scopeKey{}, s), func() { s.closed.Store(true) }
}

// Bind installs the first successful job authentication for this request.
// Only the authenticator knows the original claim.
func Bind(ctx context.Context, verify Verify) {
	if req, ok := ctx.Value(requestKey{}).(*request); ok {
		req.verify.CompareAndSwap(nil, &verify)
	}
}

// Recheck verifies the authenticated claim against the consumer job just
// before use. Only nil allows the read. The caller still checks sharing policy
// and records any refusal.
func Recheck(ctx context.Context, p identity.Principal, consumer *job.Job) error {
	s, ok := ctx.Value(scopeKey{}).(*scope)
	if !ok || s.closed.Load() {
		return ErrNotBound
	}

	verify := s.req.verify.Load()
	if verify == nil || *verify == nil {
		return ErrNotBound
	}

	if ctx.Err() != nil {
		return ErrUnavailable
	}

	switch err := (*verify)(ctx, p, consumer); {
	case errors.Is(err, ErrChanged):
		return ErrChanged
	case err != nil:
		// Defense in depth: the token service returns only the errors of this
		// package. This check stays so that no other Verify can put driver text
		// into the error. It does not rely on the token service.
		return ErrUnavailable
	}

	// The request can end while the check reads the store.
	if ctx.Err() != nil {
		return ErrUnavailable
	}

	if s.closed.Load() {
		return ErrNotBound
	}

	return nil
}
