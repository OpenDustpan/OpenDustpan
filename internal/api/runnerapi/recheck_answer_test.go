package runnerapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/recheck"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestRefusalAfterTheBodyHasTheFormOfTheProtocol proves that a caller whom the server
// refuses after the body gets the error shape that a runner and the wrapper read.
func TestRefusalAfterTheBodyHasTheFormOfTheProtocol(t *testing.T) {
	t.Parallel()

	w := newClaimWorld(t, allowAllAuthorizer{})
	r, watch := recheck.Start(
		httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/runner/v1/workspaces/"+w.wsID+"/claims",
			strings.NewReader(`{}`)),
		recheck.Hooks{
			Answer:  func(_ context.Context, rw http.ResponseWriter, _ error) { rw.WriteHeader(http.StatusTeapot) },
			Refused: func(context.Context, recheck.Refusal) {},
		},
	)
	r.Header.Set("Dustpan-Release", "0.4.0")

	var check recheck.Check

	check.Repeat = func() error { return identity.ErrUnauthenticated }
	recheck.Add(r.Context(), check)

	rec := httptest.NewRecorder()
	watch.Serve(rec, r, w.env.handler)

	var body protocol.Error
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", rec.Body, err)
	}

	if rec.Code != http.StatusUnauthorized || body.Code != protocol.ErrorBadProof || body.Message == "" {
		t.Errorf("answer = %d %+v, want the refusal of the protocol", rec.Code, body)
	}
}
