package registrystore_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/registrystore"
)

// TestHoldsAdded proves that a set of holds is taken as a whole or not at all: a
// statement that took a part of it is an error, not a hold.
func TestHoldsAdded(t *testing.T) {
	t.Parallel()

	h := registrystore.Holds{
		Holder: "one", Purpose: registrystore.HoldPublish, BlockedBy: registrystore.HoldDelete,
		Hashes: []string{"a", "b", "c"}, TTL: 0,
	}

	for _, tc := range []struct {
		rows   int64
		added  bool
		failed bool
	}{
		{0, false, false}, {1, false, true}, {2, false, true}, {3, true, false}, {4, false, true},
	} {
		added, err := h.Added(tc.rows)
		if added != tc.added || (err != nil) != tc.failed {
			t.Errorf("Added(%d) = %v, %v, want %v and an error: %v", tc.rows, added, err, tc.added, tc.failed)
		}
	}
}
