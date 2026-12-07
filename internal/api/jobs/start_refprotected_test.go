package jobs_test

import (
	"net/http"
	"strings"
	"testing"
)

// TestStartRefusesRefProtectedField proves that a start body that carries
// refProtected is refused at the boundary: startBody has no such field and
// the decoder rejects unknown fields, so the service never sees the flag.
func TestStartRefusesRefProtectedField(t *testing.T) {
	t.Parallel()

	with := newStartHandler(t, newAuthorizer(readsNamespace()...), newFakeJobs(), newFakeStarter(t), nil)

	body := `{"unit":{"tool":"opentofu","name":"net"},"operation":"plan","pool":"ci",` +
		`"location":{"repository":"acme/infra","ref":"main","directory":"net"},` +
		`"reason":"check","refProtected":true}`

	for _, b := range []string{
		body,
		`{"unit":{"tool":"opentofu","name":"net"},"operation":"plan","pool":"ci",` +
			`"location":{"repository":"acme/infra","ref":"main","directory":"net"},` +
			`"reason":"check","refProtected":false}`,
	} {
		rec := post(t, with, testToken, b)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST body with refProtected = %d, want 400", rec.Code)
		}

		if !strings.Contains(rec.Body.String(), "is not valid") {
			t.Errorf("body = %q, want the body error", rec.Body.String())
		}
	}
}
