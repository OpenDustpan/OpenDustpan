package access_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestUnitRunPlanBuiltInRoles pins which built-in role holds unit:run-plan.
// The action is in the data family, so the roles that hold the whole data
// family hold it. planner holds it, and writer and maintainer hold the actions
// of planner. Every other built-in role does not.
func TestUnitRunPlanBuiltInRoles(t *testing.T) {
	t.Parallel()

	cases := []struct {
		role string
		want bool
	}{
		{role: access.RoleViewer, want: false},
		{role: access.RoleAuditor, want: false},
		{role: access.RoleSecretViewer, want: false},
		{role: access.RolePlanner, want: true},
		{role: access.RoleWriter, want: true},
		{role: access.RoleMaintainer, want: true},
		{role: access.RoleAdmin, want: true},
		{role: access.RoleInstallationOperator, want: false},
		{role: access.RoleAccountAdministrator, want: true},
		{role: access.RoleSiteAdministrator, want: true},
		{role: access.RoleTokenManager, want: false},
		{role: access.RoleHousekeepingAgentRevealSweep, want: false},
		{role: access.RoleHousekeepingAgentRunReaper, want: false},
		{role: access.RoleHousekeepingArtifactSweep, want: false},
		{role: access.RoleHousekeepingBlobSweep, want: false},
		{role: access.RoleHousekeepingCheckpointSweep, want: false},
		{role: access.RoleHousekeepingChangeOrderExpiry, want: false},
		{role: access.RoleHousekeepingGrantExpiry, want: false},
		{role: access.RoleHousekeepingHistoryRetention, want: false},
		{role: access.RoleHousekeepingIssuerRotation, want: false},
		{role: access.RoleHousekeepingItemKeyCleanup, want: false},
		{role: access.RoleHousekeepingJobReconcile, want: false},
		{role: access.RoleHousekeepingNameLockPrune, want: false},
		{role: access.RoleHousekeepingProfilePurge, want: false},
		{role: access.RoleHousekeepingRegistrySweep, want: false},
		{role: access.RoleHousekeepingSavedViewCleanup, want: false},
		{role: access.RoleHousekeepingSourceSweep, want: false},
		{role: access.RoleHousekeepingTempAdminExpiry, want: false},
		{role: access.RoleHousekeepingTokenSweep, want: false},
		{role: access.RoleHousekeepingWriteBackCleanup, want: false},
		{role: access.RoleFreezeBreaker, want: false},
		{role: access.RoleGateBreaker, want: false},
		{role: access.RoleInstallationGateBreaker, want: false},
		{role: access.RoleAgentToolsRead, want: false},
		{role: access.RoleAgentTools, want: true},
	}

	if got, want := len(cases), len(access.BuiltInRoles()); got != want {
		t.Fatalf("table has %d roles, catalog has %d", got, want)
	}

	for _, tc := range cases {
		r, ok := access.BuiltInRole(tc.role)
		if !ok {
			t.Fatalf("no built-in role %q", tc.role)
		}

		if got := r.Has(identity.ActionUnitRunPlan); got != tc.want {
			t.Errorf("%s holds unit:run-plan = %t, want %t", tc.role, got, tc.want)
		}
	}
}
