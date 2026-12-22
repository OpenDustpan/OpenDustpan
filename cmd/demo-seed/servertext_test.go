package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/servertext"
)

// TestSeedErrorHoldsNoToken seeds a server that sends the token back in its
// error.
func TestSeedErrorHoldsNoToken(t *testing.T) {
	t.Parallel()

	const fakeToken = "fake-token-for-tests"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad header "+r.Header.Get("Authorization"), http.StatusBadRequest)
	}))
	defer srv.Close()

	err := runSeed(t.Context(), io.Discard, srv.URL, fakeToken, seedOptions{skipBackup: true})
	if err == nil || strings.Contains(err.Error(), fakeToken) || !strings.Contains(err.Error(), servertext.Removed) {
		t.Errorf("error = %v, want no token", err)
	}
}
