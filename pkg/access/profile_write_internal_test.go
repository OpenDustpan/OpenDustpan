package access

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

// TestWriteReachProfileFolderFailsClosed proves that the folder read inside
// the transaction of a write fails when the reads of the write do not answer
// the folder of a profile: the reach of a grant write never leaves out a
// grant on a profile.
func TestWriteReachProfileFolderFailsClosed(t *testing.T) {
	t.Parallel()

	obj, err := identity.ProfileObject("acme", "prf-aws")
	if err != nil {
		t.Fatal(err)
	}

	for name, r := range map[string]writeReach{
		"no reads":                    {reads: nil},
		"reads with no profile reads": {reads: failingReach{ReachReads: nil, grants: nil, grantsErr: nil, rolesErr: nil}},
	} {
		if _, found, err := r.ProfileFolder(t.Context(), obj); !errors.Is(err, errNoReachReadInWrite) || found {
			t.Errorf("%s: folder = %t, %v, want errNoReachReadInWrite", name, found, err)
		}
	}
}
