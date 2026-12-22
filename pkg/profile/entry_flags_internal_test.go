package profile

import (
	"slices"
	"testing"
)

// TestFlagOfAnEntryWithNoID compares two stored documents whose entries have no
// ID. Nothing shows that they are the same entry, so the flag is a change.
func TestFlagOfAnEntryWithNoID(t *testing.T) {
	t.Parallel()

	doc, err := ParseDocument([]byte(
		"schemaVersion: 1\nvalues:\n  a: { $sealed: eA==, $access: read, $allowUntrustedPreviews: true }\n"))
	if err != nil {
		t.Fatalf("ParseDocument: %v", err)
	}

	got := flagChanges(doc, doc, arrival{plain: nil, noID: nil})
	if !slices.Equal(got, []string{"values.a"}) {
		t.Errorf("flagChanges = %v, want values.a", got)
	}
}
