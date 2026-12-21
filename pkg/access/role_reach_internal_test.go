package access

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

// The delegation family has only one action. Use other actions to test the order.
func TestSortedRoleReach(t *testing.T) {
	t.Parallel()

	obj := identity.NamespaceObject("acme")
	first := HeldAction{Action: identity.ActionNamespaceRead, Object: obj}
	last := HeldAction{Action: identity.ActionPrincipalManageTokens, Object: obj}
	got := sortedRoleReach([]HeldAction{last, first, last, first})
	want := []HeldAction{first, last}

	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
