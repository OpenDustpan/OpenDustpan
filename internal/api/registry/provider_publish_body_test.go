package registry_test

import (
	"net/http"
	"strings"
	"testing"
)

// providerMalformedReason is the reason of the audit entry of a provider publish
// whose body cannot be read or decoded.
const providerMalformedReason = "provider publish with a body that is not valid"

// TestProviderPublish_MalformedBodyWritesEntry sends a body that is not valid to
// the provider publish route as a caller with the publish action. The route
// answers 400, stores no release and writes exactly one denied publish entry of
// the caller with the fixed reason. The entry holds no text of the body.
func TestProviderPublish_MalformedBodyWritesEntry(t *testing.T) {
	t.Parallel()

	const bodyText = "files-marker-7f3a"

	for _, tt := range []struct {
		name string
		body string
	}{
		{"not JSON", "{" + bodyText},
		{"JSON of the wrong type", `["` + bodyText + `"]`},
		{"an unknown field", `{"` + bodyText + `": 1}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			counter := countReleaseCalls(f)

			got := f.call(t, "admin", http.MethodPut, base+"/providers/payments/versions/1.0.0", []byte(tt.body))
			wantCode(t, "publish with a malformed body", got, http.StatusBadRequest)

			if n := counter.publishes.Load(); n != 0 {
				t.Errorf("the release store got %d publish calls, want 0", n)
			}

			matched := deniedEntriesIn(t, f, "acme", providerMalformedReason)
			if len(matched) != 1 {
				t.Fatalf("got %d denied entries with the reason %q, want 1: %+v",
					len(matched), providerMalformedReason, matched)
			}

			e := matched[0]
			if e.Subject != "admin" || e.Action != string(pub) {
				t.Errorf("subject, action = %q, %q, want admin, %q", e.Subject, e.Action, pub)
			}

			if text := entryText(e); strings.Contains(text, bodyText) {
				t.Errorf("the audit entry holds text of the body: %s", text)
			}
		})
	}
}
