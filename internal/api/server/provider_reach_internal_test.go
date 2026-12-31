package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

// TestProviderReachWithNoAccessService proves that a server with no access
// service gives the store no check. The store refuses a create with no check, so
// such a server creates no provider for a caller that it cannot check.
func TestProviderReachWithNoAccessService(t *testing.T) {
	t.Parallel()

	var (
		h      Handler
		caller identity.Principal
	)

	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, signInProvidersPath, http.NoBody)
	if h.providerReach(r, caller) != nil {
		t.Error("a server with no access service has a check, want none")
	}
}
