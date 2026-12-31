package pulumi

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/stack"
)

// TestCreatedBy proves that only a matching stable creator ID ends an update.
// A subject alone, the same subject with another stable ID, and an empty ID
// never match.
func TestCreatedBy(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		creatorID string
		callerID  string
		want      bool
	}{
		{"the same stable ID", "prn-alice", "prn-alice", true},
		{"another stable ID with the same subject", "prn-alice-old", "prn-alice-new", false},
		{"a creator with no stable ID", "", "prn-alice", false},
		{"a caller with no stable ID", "prn-alice", "", false},
		{"neither has a stable ID", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var u stack.Update
			u = u.WithCreatedByPrincipalID(tc.creatorID)

			if got := createdBy(u, tc.callerID); got != tc.want {
				t.Errorf("createdBy(%q, %q) = %t, want %t", tc.creatorID, tc.callerID, got, tc.want)
			}
		})
	}
}
