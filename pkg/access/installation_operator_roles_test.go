package access_test

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestInstallationOperatorLeavesOutBreakFreeze proves that the role
// installation-operator does not hold the action namespace:break-freeze, which
// is an operator action that only freeze-breaker and site-administrator hold.
// The role still holds the other actions of the operator family, so the test
// also fails when the role loses its whole set.
func TestInstallationOperatorLeavesOutBreakFreeze(t *testing.T) {
	t.Parallel()

	breakFreeze := identity.ActionNamespaceBreakFreeze

	tests := []struct {
		role string
		want bool
	}{
		{role: access.RoleInstallationOperator, want: false},
		{role: access.RoleFreezeBreaker, want: true},
		{role: access.RoleSiteAdministrator, want: true},
	}

	for _, tt := range tests {
		r, ok := access.BuiltInRole(tt.role)
		if !ok {
			t.Fatalf("no built-in role %q", tt.role)
		}

		if got := slices.Contains(r.Actions, breakFreeze); got != tt.want {
			t.Errorf("%s holds %s = %t, want %t", tt.role, breakFreeze, got, tt.want)
		}
	}

	operator, _ := access.BuiltInRole(access.RoleInstallationOperator)
	if len(operator.Actions) == 0 {
		t.Error("installation-operator holds no action of the operator family")
	}
}
