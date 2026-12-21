package access

import (
	"cmp"
	"slices"

	"opendustpan.org/opendustpan/pkg/identity"
)

// RoleApprovedReach returns the distinct delegation actions of role on obj,
// sorted by action. It returns nil if the role has no delegation action.
func RoleApprovedReach(role Role, obj identity.Object) []HeldAction {
	var reach []HeldAction

	for _, action := range role.Actions {
		if isDelegationAction(action) {
			reach = append(reach, HeldAction{Action: action, Object: obj})
		}
	}

	return sortedRoleReach(reach)
}

// All pairs have the same object, so only the action determines the order.
func sortedRoleReach(reach []HeldAction) []HeldAction {
	slices.SortFunc(reach, func(a, b HeldAction) int {
		return cmp.Compare(a.Action, b.Action)
	})

	return slices.Compact(reach)
}

func isDelegationAction(action identity.Action) bool {
	return families[action] == FamilyDelegation
}
