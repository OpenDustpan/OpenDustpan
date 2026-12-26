package server

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestSwitchChangeNeedsARecorder proves that a handler with no store that
// records the change refuses it before it reads or writes a namespace.
func TestSwitchChangeNeedsARecorder(t *testing.T) {
	t.Parallel()

	var (
		h Handler
		p identity.Principal
	)

	r := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/", http.NoBody)

	_, err := h.setNamespaceOverrides(
		r, p, identity.NamespaceObject("acme"), namespace.Overrides{Forced: true, Unlocked: true},
	)
	if !errors.Is(err, errNoNamespaceRecorder) {
		t.Fatalf("change with no recorder: err = %v, want errNoNamespaceRecorder", err)
	}
}
