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
	// detail names the object and the cause for the reason of the entry.
	detail string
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

// noteGateRefusalDetail keeps detail for the reason of the entry of a refusal.
func noteGateRefusalDetail(ctx context.Context, detail string) {
	ref, ok := ctx.Value(gateRefusalKey{}).(*gateRefusal)
	if !ok {
		return
	}

	ref.mu.Lock()
	defer ref.mu.Unlock()

	ref.detail = detail
}

// take returns the kept error, or nil, after a flag that says whether the handler audited it.
func (g *gateRefusal) take() (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.audited, g.err
}

// reason returns the reason of the entry of a refusal with code.
func (g *gateRefusal) reason(code string) string {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.detail == "" {
		return code
	}

	return code + ": " + g.detail
}

// auditGateRefusal wraps a gate configuration write. Each refusal that the
// handler answers writes one audit entry for action on the object: the
// caller, the object, the error code and the time. A refusal of a 5xx status
// has the outcome failure, any other refusal has the outcome denied. The
// entry is best effort, as the entry of the fresh sign-in refusal.
//
// Defense in depth: the service and the handler refuse a bad write on their
// own. This wrapper does not rely on them to write the entry, so a new
// refusal path in a handler cannot answer without a record. A replay of a
// stored refusal, for a repeated Idempotency-Key, writes no second entry: the
// first request wrote it.
func (h *Handler) auditGateRefusal(action identity.Action, serve RouteHandler) RouteHandler {
	return func(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
		ref := &gateRefusal{mu: sync.Mutex{}, err: nil, audited: false, detail: ""}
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
		}, ref.reason(code))
	}
}
