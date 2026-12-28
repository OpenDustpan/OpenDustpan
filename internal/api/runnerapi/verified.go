package runnerapi

import "context"

// callerKey is the key of a callerState in a context.
type callerKey struct{}

// callerState tells whether the server verified the caller of one request. The
// goroutine of the request is the only one that uses it.
type callerState struct{ verified bool }

// withCaller returns ctx with a caller that is not verified yet. The registration
// wrapper calls it for each request.
func withCaller(ctx context.Context) context.Context {
	return context.WithValue(ctx, callerKey{}, &callerState{verified: false})
}

// markVerified records that a proof or a token of the request of ctx verified. Call
// it right after the check, and never before: a refusal before it logs at Debug.
func markVerified(ctx context.Context) {
	if c, ok := ctx.Value(callerKey{}).(*callerState); ok {
		c.verified = true
	}
}

// callerVerified reports whether a proof or a token of the request of ctx
// verified. It is false for a context with no caller.
func callerVerified(ctx context.Context) bool {
	c, ok := ctx.Value(callerKey{}).(*callerState)

	return ok && c.verified
}
