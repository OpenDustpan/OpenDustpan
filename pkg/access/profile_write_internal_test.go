package access

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

// TestWriteReachProfileFolderFailsClosed proves that the folder read inside
// the transaction of a write fails when the write has no reads: the reach of a
// grant write never leaves out a grant on a profile.
func TestWriteReachProfileFolderFailsClosed(t *testing.T) {
	t.Parallel()

	obj, err := identity.ProfileObject("acme", "prf-aws")
	if err != nil {
		t.Fatal(err)
	}

	r := writeReach{reads: nil}
	if _, found, err := r.ProfileFolder(t.Context(), obj); !errors.Is(err, errNoReachReadInWrite) || found {
		t.Errorf("folder = %t, %v, want errNoReachReadInWrite", found, err)
	}
}
