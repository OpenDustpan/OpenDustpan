package profile

import (
	"slices"
	"testing"
)

// TestFlagWithNoID compares two stored documents whose login
// block has no ID. Nothing shows that it is the same block, so the flag is a change.
func TestFlagWithNoID(t *testing.T) {
	t.Parallel()

	doc, err := ParseDocument([]byte(
		"schemaVersion: 1\nproviders:\n  p: { use: login/x, allowUntrustedPreviews: true }\n",
	))
	if err != nil {
		t.Fatalf("ParseDocument: %v", err)
	}

	got := flagChanges(doc, doc, arrival{plain: nil, noID: nil}, nil)
	if !slices.Equal(got, []string{"providers.p"}) {
		t.Errorf("flagChanges = %v, want providers.p", got)
	}
}
