package registry_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apiregistry "opendustpan.org/opendustpan/internal/api/registry"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestPluginReleaseAnswer_FailedAnswerWritesEntry sends a result that is not a
// registry.Release to the send step of the plugin publish, as if the service
// returned another type. The answer is 500 with no release document, and the
// send writes exactly one publish entry of the caller with the outcome failure,
// the fixed reason and no text of the result. It fails when the entry of the
// failed answer is removed, and when its outcome is denied.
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

	page, err := f.store.List(t.Context(), "acme", audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	var matched []audit.Entry

	for i := range page.Entries {
		if page.Entries[i].Reason == apiregistry.FailedAnswerReason {
			matched = append(matched, page.Entries[i])
		}
	}

	if len(matched) != 1 {
		t.Fatalf("got %d entries with the reason %q, want 1: %+v",
			len(matched), apiregistry.FailedAnswerReason, matched)
	}

	e := matched[0]
	if e.Subject != "admin" || e.Action != string(identity.ActionRegistryPublish) {
		t.Errorf("subject, action = %q, %q, want admin, %q", e.Subject, e.Action, identity.ActionRegistryPublish)
	}

	// The service stored the release and wrote its success entry before the
	// answer failed, so the entry is a failure and not a denial.
	if e.Outcome != audit.OutcomeFailure {
		t.Errorf("outcome = %q, want %q", e.Outcome, audit.OutcomeFailure)
	}

	if text := entryText(e); strings.Contains(text, marker) {
		t.Errorf("the audit entry holds text of the result: %s", text)
	}
}
