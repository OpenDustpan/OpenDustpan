package tfe

import (
	"net/http"

	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/internal/errcode"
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

// refuseSlow answers 503 for a body that arrived too slowly, and reports whether
// it answered. A caller asks it before it answers with the error of the service.
func (h *Handler) refuseSlow(w http.ResponseWriter, r *http.Request, lease *bodygate.Lease) bool {
	if !lease.Slow() {
		return false
	}

	h.writeBusy(w, r, bodygate.ErrSlow)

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
