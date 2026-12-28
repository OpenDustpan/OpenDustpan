package access

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

// TestLimitSnapshotAnswersOneQuestion proves that the answer that a write reads
// before its transaction holds for one caller, one action and the installation,
// and that each other question is refused and not read as "no limit".
func TestLimitSnapshotAnswersOneQuestion(t *testing.T) {
	t.Parallel()

	var root, other identity.Principal

	root.Subject, other.Subject = "root", "other"
	manage, server := identity.ActionServerManageAccess, identity.ServerObject()
	s := limitSnapshot{subject: "root", answers: map[identity.Action]error{identity.ActionServerManageAccess: nil}}

	if err := s.ProbeLimits(t.Context(), root, manage, server); err != nil {
		t.Fatalf("the question of the snapshot = %v, want nil", err)
	}

	for name, err := range map[string]error{
		"another caller": s.ProbeLimits(t.Context(), other, manage, server),
		"another action": s.ProbeLimits(t.Context(), root, identity.ActionServerManageRoles, server),
		"another object": s.ProbeLimits(t.Context(), root, manage, identity.NamespaceObject("acme")),
	} {
		if !errors.Is(err, errLimitNotRead) {
			t.Errorf("%s = %v, want errLimitNotRead", name, err)
		}
	}
}
