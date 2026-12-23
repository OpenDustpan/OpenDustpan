package profile_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/profile"
)

// TestStoredBlockNeverStoreParses proves that a stored revision with the key on a
// block can still be read: only a create and a save refuse it.
func TestStoredBlockNeverStoreParses(t *testing.T) {
	t.Parallel()

	doc := "schemaVersion: 1\nproviders: { v: { use: login/vault, neverStore: true } }\n"
	if _, err := profile.ParseDocument([]byte(doc)); err != nil {
		t.Errorf("ParseDocument = %v, want no error", err)
	}
}
