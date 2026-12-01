package registry_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apiregistry "opendustpan.org/opendustpan/internal/api/registry"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestPluginReleaseAnswer_FailedAnswerWritesEntry sends a result that is not a
// registry.Release to the send step of the plugin publish, as if the service
// returned another type. The answer is 500 with no release document, and the
// send writes exactly one denied publish entry of the caller with the fixed
// reason and no text of the result. It fails when the entry of the failed
// answer is removed.
func TestPluginReleaseAnswer_FailedAnswerWritesEntry(t *testing.T) {
	t.Parallel()

	const marker = "result-marker-5c1e"

	f := newFixture(t)

	var p identity.Principal

	p.Subject = "admin"

	r := httptest.NewRequestWithContext(t.Context(), http.MethodPut, base+"/plugins/aws-extra/versions/1.0.0", nil)
	r.SetPathValue("namespace", "acme")
	r.SetPathValue("name", "aws-extra")
	r.SetPathValue("version", "1.0.0")

	w := httptest.NewRecorder()
	f.handler.SendPluginRelease(w, r, p, "acme", marker)

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("answer = %d, want 500", w.Code)
	}

	if body := w.Body.String(); strings.Contains(body, marker) || strings.Contains(body, "publishedBy") {
		t.Fatalf("the answer holds the result or a release document: %s", body)
	}

	matched := unauthenticatedEntriesFor(t, f, apiregistry.FailedAnswerReason)
	if len(matched) != 1 {
		t.Fatalf("got %d denied entries with the reason %q, want 1: %+v",
			len(matched), apiregistry.FailedAnswerReason, matched)
	}

	e := matched[0]
	if e.Subject != "admin" || e.Action != string(identity.ActionRegistryPublish) {
		t.Errorf("subject, action = %q, %q, want admin, %q", e.Subject, e.Action, identity.ActionRegistryPublish)
	}

	if text := entryText(e); strings.Contains(text, marker) {
		t.Errorf("the audit entry holds text of the result: %s", text)
	}
}
