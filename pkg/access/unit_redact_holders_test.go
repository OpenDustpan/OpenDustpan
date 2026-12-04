package access_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestOnlyTheDataFamilyRolesAndTheRetentionRoleHoldUnitRedact checks every
// built-in role: the roles that hold unit:redact are admin, the roles that
// include the data family, and the housekeeping role of the history retention.
// No other built-in role of a namespace or of a unit holds it.
func TestOnlyTheDataFamilyRolesAndTheRetentionRoleHoldUnitRedact(t *testing.T) {
	t.Parallel()

	want := map[string]bool{
		access.RoleAdmin:                        true,
		access.RoleAccountAdministrator:         true,
		access.RoleSiteAdministrator:            true,
		access.RoleHousekeepingHistoryRetention: true,
	}

	roles := access.BuiltInRoles()
	for i := range roles {
		r := &roles[i]
		if got := r.Has(identity.ActionUnitRedact); got != want[r.ID] {
			t.Errorf("built-in role %q holds unit:redact = %t, want %t", r.ID, got, want[r.ID])
		}
	}
}
