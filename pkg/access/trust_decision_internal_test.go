package access

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

// TestProtectedInWriteNeedsTheReachPorts proves that a check with no reads of the
// write refuses, and never answers that the group is not protected.
func TestProtectedInWriteNeedsTheReachPorts(t *testing.T) {
	t.Parallel()

	s := coverService()

	var noPorts ReachConfig

	s.reach = noPorts

	protected, err := s.protectedInWrite(t.Context(), nil, "grp-1")
	if !errors.Is(err, ErrProtectionUnreadable) || !errors.Is(err, identity.ErrDenied) || protected {
		t.Fatalf("protected = %t, %v, want ErrProtectionUnreadable", protected, err)
	}
}
