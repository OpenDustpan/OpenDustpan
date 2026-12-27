package tfe

import (
	"errors"
	"fmt"
	"net/http"

	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// hold reserves the bytes of one large body for the caller owner. It answers 503
// with Retry-After when they do not fit. On success the caller releases the lease
// once the body is served.
func (h *Handler) hold(w http.ResponseWriter, r *http.Request, owner string, n int64) (*bodygate.Lease, bool) {
	lease, err := h.gate.Open(w, r, owner, n)
	if err != nil {
		h.writeBusy(w, r, err)

		return nil, false
	}

	return lease, true
}

// holdCost reserves n bytes at once for the caller owner, for a request that uses the
// memory without a large body. hold alone reserves only the bytes of a body that
// arrived. A cost of 0 needs no room, so it passes also when the budget is full. It
// answers as hold does. On success the caller calls the returned function once the
// request is served.
func (h *Handler) holdCost(w http.ResponseWriter, r *http.Request, owner string, n int64) (func(), bool) {
	if n == 0 {
		return func() {}, true
	}

	lease, ok := h.hold(w, r, owner, n)
	if !ok {
		return nil, false
	}

	if err := lease.Charge(n); err != nil {
		lease.Release()
		h.writeBusy(w, r, err)

		return nil, false
	}

	return lease.Release, true
}

// refuseLate answers 503 for a body that arrived too slowly, or that found no memory
// for its next bytes, and reports whether it answered. A body that can never fit gets 413,
// because another try cannot succeed. A caller asks it before it answers with the error
// of the service.
func (h *Handler) refuseLate(w http.ResponseWriter, r *http.Request, lease *bodygate.Lease) bool {
	err := lease.Refusal()
	if err == nil {
		return false
	}

	if discardErr := lease.Discard(h.maxState); discardErr != nil {
		h.logger.DebugContext(r.Context(), "the rest of a refused body did not arrive")
	}

	if errors.Is(err, bodygate.ErrNeverFits) {
		h.writeError(r.Context(), w, fmt.Errorf("%w: %w", workspace.ErrBudgetTooSmall, err))

		return true
	}

	h.writeBusy(w, r, err)

	return true
}

// writeBusy answers a large body that gets no reservation, or that loses it.
func (h *Handler) writeBusy(w http.ResponseWriter, r *http.Request, err error) {
	bodygate.SetRetryAfter(w)
	h.writeClassError(r.Context(), w, errorClass{
		status: http.StatusServiceUnavailable, title: titleServiceUnavailable,
		detail: err.Error() + ": try again in one second", code: errcode.StateVersionBusy, args: nil,
	})
}
