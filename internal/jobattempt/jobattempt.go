// Package jobattempt carries the attempt of a job from the authentication of its
// job token to the service that stores a state version. The attempt is data of the
// durable claim, so the public principal does not hold it.
package jobattempt

import (
	"context"
	"errors"
	"sync/atomic"

	"opendustpan.org/opendustpan/pkg/identity"
)

// ErrNotBound means that no job token of the job authenticated this request. Its
// text is fixed, so the error carries no claim.
var ErrNotBound = errors.New("the request has no attempt of the job")

type (
	requestKey struct{}
	// request holds the attempt of the first job token of one request.
	request struct{ bound atomic.Pointer[binding] }
	// binding is the attempt of one job.
	binding struct {
		jobID   string
		attempt identity.JobAttempt
	}
)

// WithRequest prepares ctx to hold the attempt of one request, and keeps the place
// that ctx has already. The server calls it before the first authentication: the
// authenticator can remember its answer for the later steps of the request.
func WithRequest(ctx context.Context) context.Context {
	if _, ok := ctx.Value(requestKey{}).(*request); ok {
		return ctx
	}

	return context.WithValue(ctx, requestKey{}, new(request))
}

// Bind installs the attempt of the first job token that authenticated the request.
// Only the authenticator of the job tokens calls it.
func Bind(ctx context.Context, jobID string, attempt identity.JobAttempt) {
	if req, ok := ctx.Value(requestKey{}).(*request); ok {
		req.bound.CompareAndSwap(nil, &binding{jobID: jobID, attempt: attempt})
	}
}

// Of returns the attempt of the job jobID that authenticated the request. It returns
// ErrNotBound for a request with no attempt, and for the attempt of another job. A
// caller must refuse the request then.
func Of(ctx context.Context, jobID string) (identity.JobAttempt, error) {
	none := identity.StoredJobAttempt("")

	req, ok := ctx.Value(requestKey{}).(*request)
	if !ok {
		return none, ErrNotBound
	}

	b := req.bound.Load()
	if b == nil || jobID == "" || b.jobID != jobID || !b.attempt.Known() {
		return none, ErrNotBound
	}

	return b.attempt, nil
}
