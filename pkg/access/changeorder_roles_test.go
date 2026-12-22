package access_test

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestChangeOrderActionsFollowUnitActions checks the rule of the built-in
// roles: a role holds changeorder:read exactly when it holds unit:read, and
// changeorder:author exactly when it holds unit:run-plan. Both actions are in
// the data family, so a grant on a namespace or a unit gives them.
func TestChangeOrderActionsFollowUnitActions(t *testing.T) {
	t.Parallel()

	for _, action := range []identity.Action{identity.ActionChangeOrderRead, identity.ActionChangeOrderAuthor} {
		if f, ok := access.FamilyOf(action); !ok || f != access.FamilyData {
			t.Errorf("FamilyOf(%s) = %q, %v, want %q", action, f, ok, access.FamilyData)
		}

		if !slices.Contains(identity.Actions(), action) {
			t.Errorf("identity.Actions() has no %s", action)
		}
	}

	rules := []struct {
		unit, changeOrder identity.Action
	}{
		{unit: identity.ActionUnitRead, changeOrder: identity.ActionChangeOrderRead},
		{unit: identity.ActionUnitRunPlan, changeOrder: identity.ActionChangeOrderAuthor},
	}

	for _, role := range access.BuiltInRoles() {
		for _, rule := range rules {
			hasUnit := slices.Contains(role.Actions, rule.unit)
			hasChangeOrder := slices.Contains(role.Actions, rule.changeOrder)

			if hasUnit != hasChangeOrder {
				t.Errorf("role %s: holds %s = %v and %s = %v, want the same",
					role.ID, rule.unit, hasUnit, rule.changeOrder, hasChangeOrder)
			}
		}
	}
}
