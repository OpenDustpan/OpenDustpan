package runnerapi

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// NewRefusalHandler returns a handler with only what the entry of a refused
// request needs: the recorder of refusals over store.
func NewRefusalHandler(store audit.Store) (*Handler, error) {
	rec, err := refusal.New(identity.AdminOnly{}, store, nil, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		return nil, err
	}

	var h Handler

	h.refusals = rec

	return &h, nil
}

// RefuseStoreError calls the steps that write the entry of a request and of a
// join that a store refused with err.
func RefuseStoreError(ctx context.Context, h *Handler, err error) error {
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", http.NoBody)

	return h.refuseJoin(r, joinStoreReason(err), "", h.refuseRequest(r, requestRefusedStore, "", err))
}

// ParseJoinWithoutRelease calls the parse of a join whose request has no
// release header.
func ParseJoinWithoutRelease(ctx context.Context, h *Handler) error {
	_, err := h.parseJoin(httptest.NewRequestWithContext(ctx, http.MethodPost, "/", http.NoBody), []byte(`{}`))

	return err
}
