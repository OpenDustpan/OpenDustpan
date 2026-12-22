package pulumi

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
)

// TestCreatedBy proves that a caller with no subject is not the creator of an
// update that names no creator.
func TestCreatedBy(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		creator string
		caller  string
		want    bool
	}{
		{"alice", "alice", true},
		{"alice", "bob", false},
		{"alice", "", false},
		{"", "bob", false},
		{"", "", false},
	} {
		var (
			u stack.Update
			p identity.Principal
		)

		u.CreatedBy, p.Subject = tc.creator, tc.caller

		if got := createdBy(u, p); got != tc.want {
			t.Errorf("createdBy(%q, %q) = %t, want %t", tc.creator, tc.caller, got, tc.want)
		}
	}
}
