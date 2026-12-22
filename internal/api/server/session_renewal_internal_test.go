package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestRenewSessionStopsWithNoGeneration proves that the generation 0 never
// reaches the session service: the sign-in state of this handler has none, so a
// call of it would panic.
func TestRenewSessionStopsWithNoGeneration(t *testing.T) {
	t.Parallel()

	var (
		state  signInState
		caller sessionCaller
	)

	h := new(Handler)
	h.signIn = &state

	rec := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", http.NoBody)

	h.renewSession(t.Context(), rec, r, &caller, 0)

	if cookies := rec.Result().Cookies(); len(cookies) != 0 {
		t.Fatalf("cookies = %v, want none", cookies)
	}
}
