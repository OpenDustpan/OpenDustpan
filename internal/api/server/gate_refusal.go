package server

import (
	"context"
	"net/http"
	"sync"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// gateRefusalKey is the context key of a gateRefusal.
type gateRefusalKey struct{}

// gateRefusal holds the last error that a gate configuration write answered.
// writeError sets it, and auditGateRefusal reads it after the handler
// returns.
type gateRefusal struct {
	mu      sync.Mutex
	err     error
	audited bool
}

// noteGateRefusal keeps err in the gateRefusal of ctx, when ctx has one.
func noteGateRefusal(ctx context.Context, err error) {
	ref, ok := ctx.Value(gateRefusalKey{}).(*gateRefusal)
	if !ok {
		return
	}

	ref.mu.Lock()
	defer ref.mu.Unlock()

	ref.err = err
}

// noteGateRefusalAudited records that the handler wrote the entry of its
// refusal itself, so that auditGateRefusal writes no second entry.
func noteGateRefusalAudited(ctx context.Context) {
	ref, ok := ctx.Value(gateRefusalKey{}).(*gateRefusal)
	if !ok {
		return
	}

	ref.mu.Lock()
	defer ref.mu.Unlock()

	ref.audited = true
}

// take returns the kept error, or nil, after a flag that says whether the handler audited it.
func (g *gateRefusal) take() (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.audited, g.err
}

// auditGateRefusal wraps a gate configuration write. Each refusal that the
// handler answers writes one audit entry for action on the object: the
// caller, the object, the error code and the time. A refusal of a 5xx status
// has the outcome failure, any other refusal has the outcome denied. The
// entry is best effort, as the entry of the fresh sign-in refusal.
//
// Defense in depth: the service and the handler refuse a bad write on their
// own. This wrapper does not rely on them to write the entry, so a new
// refusal path in a handler cannot answer without a record.
func (h *Handler) auditGateRefusal(action identity.Action, serve RouteHandler) RouteHandler {
	return func(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
		ref := &gateRefusal{mu: sync.Mutex{}, err: nil, audited: false}
		r = r.WithContext(context.WithValue(r.Context(), gateRefusalKey{}, ref))

		serve(w, r, p, obj)

		audited, err := ref.take()
		if err == nil || audited {
			return
		}

		code, status := "", http.StatusInternalServerError
		if pr, ok := problemFor(err); ok {
			code, status = pr.Code, pr.Status
		}

		outcome := audit.OutcomeDenied
		if status >= http.StatusInternalServerError {
			outcome = audit.OutcomeFailure
		}

		h.appendObjectChangeReason(r, p, obj, serverChange{
			at: h.now(), action: action, object: obj.String(), outcome: outcome,
		}, code)
	}
}
