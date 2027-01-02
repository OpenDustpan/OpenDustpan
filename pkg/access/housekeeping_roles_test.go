package access_test

import (
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// housekeepingRoleCase is one row of the table "Roles of the housekeeping
// principals": the role and the exact actions that it holds.
type housekeepingRoleCase struct {
	role    string
	actions []identity.Action
}

// housekeepingRoles returns the rows of the table, in name order.
func housekeepingRoles() []housekeepingRoleCase {
	return []housekeepingRoleCase{
		{
			role:    access.RoleHousekeepingAgentRevealSweep,
			actions: []identity.Action{identity.ActionServerSweepAgentReveals},
		},
		{
			role:    access.RoleHousekeepingAgentRunReaper,
			actions: []identity.Action{identity.ActionNamespaceManageAgentRuns},
		},
		{
			role:    access.RoleHousekeepingArtifactSweep,
			actions: []identity.Action{identity.ActionServerSweepArtifacts},
		},
		{
			role:    access.RoleHousekeepingBlobSweep,
			actions: []identity.Action{identity.ActionServerSweepBlobs},
		},
		{
			role:    access.RoleHousekeepingChangeOrderExpiry,
			actions: []identity.Action{identity.ActionChangeOrderExpire},
		},
		{
			role:    access.RoleHousekeepingCheckpointSweep,
			actions: []identity.Action{identity.ActionServerSweepCheckpoints},
		},
		{
			role:    access.RoleHousekeepingGrantExpiry,
			actions: []identity.Action{identity.ActionServerExpireGrants},
		},
		{
			role:    access.RoleHousekeepingHistoryRetention,
			actions: []identity.Action{identity.ActionUnitRedact},
		},
		{
			role:    access.RoleHousekeepingIssuerRotation,
			actions: []identity.Action{identity.ActionNamespaceManageIssuer},
		},
		{
			role:    access.RoleHousekeepingItemKeyCleanup,
			actions: []identity.Action{identity.ActionNamespaceCleanUpItemKeys},
		},
		{
			role:    access.RoleHousekeepingJobReconcile,
			actions: []identity.Action{identity.ActionJobReconcile},
		},
		{
			role:    access.RoleHousekeepingNameLockPrune,
			actions: []identity.Action{identity.ActionServerPruneNameLocks},
		},
		{
			role:    access.RoleHousekeepingProfilePurge,
			actions: []identity.Action{identity.ActionProfilePurge},
		},
		{
			role:    access.RoleHousekeepingRegistrySweep,
			actions: []identity.Action{identity.ActionServerSweepRegistry},
		},
		{
			role:    access.RoleHousekeepingSavedViewCleanup,
			actions: []identity.Action{identity.ActionViewDelete},
		},
		{
			role:    access.RoleHousekeepingSourceSweep,
			actions: []identity.Action{identity.ActionServerSweepSource},
		},
		{
			role:    access.RoleHousekeepingTempAdminExpiry,
			actions: []identity.Action{identity.ActionServerExpireTemporaryAdministrators},
		},
		{
			role:    access.RoleHousekeepingTokenSweep,
			actions: []identity.Action{identity.ActionServerManageTokenPolicy},
		},
		{
			role:    access.RoleHousekeepingWriteBackCleanup,
			actions: []identity.Action{identity.ActionJobCleanUp},
		},
	}
}

func TestGrantExpiryInstallationRole(t *testing.T) {
	t.Parallel()

	purpose, ok := principal.HousekeepingPurposeNamed("grant-expiry")
	if !ok || purpose.InstallationRole() != access.RoleHousekeepingGrantExpiry || purpose.ActsInsideNamespace() {
		t.Fatal("grant expiry must hold only the grant expiry role on the installation")
	}
}

func TestHousekeepingRoles(t *testing.T) {
	t.Parallel()

	for _, tc := range housekeepingRoles() {
		t.Run(tc.role, func(t *testing.T) {
			t.Parallel()

			checkHousekeepingRole(t, tc)
		})
	}
}

// checkHousekeepingRole checks that the role of tc holds exactly the actions
// of its row of the table, each one once.
func checkHousekeepingRole(t *testing.T, tc housekeepingRoleCase) {
	t.Helper()

	r, ok := access.BuiltInRole(tc.role)
	if !ok {
		t.Fatalf("no built-in role %q", tc.role)
	}

	if len(r.Actions) != len(tc.actions) {
		t.Fatalf("role %q action count = %d, want %d", tc.role, len(r.Actions), len(tc.actions))
	}

	got := slices.Clone(r.Actions)
	want := slices.Clone(tc.actions)
	slices.Sort(got)
	slices.Sort(want)

	if !slices.Equal(got, want) {
		t.Fatalf("role %q actions = %v, want %v", tc.role, got, want)
	}
}

// TestHousekeepingRolesHoldNoForbiddenAction checks that no housekeeping role
// holds a delegation action, a token action or server:manage-principals.
func TestHousekeepingRolesHoldNoForbiddenAction(t *testing.T) {
	t.Parallel()

	housekeeping := make(map[string]bool, len(housekeepingRoles()))
	for _, tc := range housekeepingRoles() {
		housekeeping[tc.role] = true
	}

	forbidden := map[identity.Action]bool{
		identity.ActionServerManagePrincipals: true,
		identity.ActionServerReadTokens:       true,
		identity.ActionServerManageTokens:     true,
	}
	for _, a := range access.Actions(access.FamilyDelegation) {
		forbidden[a] = true
	}

	for _, r := range access.BuiltInRoles() {
		if !housekeeping[r.ID] {
			continue
		}

		for _, a := range r.Actions {
			if forbidden[a] {
				t.Errorf("housekeeping role %q holds forbidden action %s", r.ID, a)
			}
		}
	}
}

// TestHousekeepingActionsInNoOtherRole checks that the actions that exist for
// the housekeeping roles are in no other built-in role. The actions
// view:delete, namespace:manage-issuer and server:manage-token-policy are not
// in the list: roles of main hold them already.
func TestHousekeepingActionsInNoOtherRole(t *testing.T) {
	t.Parallel()

	owner := make(map[identity.Action]string)

	for _, tc := range housekeepingRoles() {
		for _, a := range tc.actions {
			owner[a] = tc.role
		}
	}

	exclusive := []identity.Action{
		identity.ActionNamespaceManageAgentRuns,
		identity.ActionNamespaceCleanUpItemKeys,
		identity.ActionServerSweepAgentReveals,
		identity.ActionServerSweepArtifacts,
		identity.ActionServerSweepBlobs,
		identity.ActionServerSweepCheckpoints,
		identity.ActionChangeOrderExpire,
		identity.ActionServerSweepSource,
		identity.ActionServerSweepRegistry,
		identity.ActionJobReconcile,
		identity.ActionJobCleanUp,
		identity.ActionServerPruneNameLocks,
		identity.ActionServerExpireTemporaryAdministrators,
		identity.ActionServerExpireGrants,
		identity.ActionProfilePurge,
	}

	for _, a := range exclusive {
		if owner[a] == "" {
			t.Fatalf("action %s is in no housekeeping role", a)
		}
	}

	for _, r := range access.BuiltInRoles() {
		for _, a := range r.Actions {
			want, isExclusive := owner[a], slices.Contains(exclusive, a)
			if isExclusive && r.ID != want {
				t.Errorf("role %q holds %s, which only role %q holds", r.ID, a, want)
			}
		}
	}

	checkUnitRedactHolders(t, owner)
}

// checkUnitRedactHolders checks the holders of unit:redact. It is not exclusive
// to a housekeeping role: the built-in admin role holds it through the data
// family, and so do the roles that include the data family. Of the
// housekeeping roles, only the history retention role holds it.
func checkUnitRedactHolders(t *testing.T, owner map[identity.Action]string) {
	t.Helper()

	if owner[identity.ActionUnitRedact] != access.RoleHousekeepingHistoryRetention {
		t.Errorf("unit:redact is held by the housekeeping role %q, want %q",
			owner[identity.ActionUnitRedact], access.RoleHousekeepingHistoryRetention)
	}

	roles := access.BuiltInRoles()

	for i := range roles {
		r := &roles[i]
		housekeeping := strings.HasPrefix(r.ID, "housekeeping-")
		holds := r.Has(identity.ActionUnitRedact)

		if housekeeping && r.ID != access.RoleHousekeepingHistoryRetention && holds {
			t.Errorf("housekeeping role %q holds unit:redact, which only the history retention role holds", r.ID)
		}

		if (r.ID == access.RoleHousekeepingHistoryRetention || r.ID == access.RoleAdmin) && !holds {
			t.Errorf("role %q lacks unit:redact", r.ID)
		}
	}
}

// TestHousekeepingActionFamilies checks the family of each action of the
// table: the two actions that the family map classifies and the other
// actions.
func TestHousekeepingActionFamilies(t *testing.T) {
	t.Parallel()

	checks := []struct {
		action identity.Action
		family access.Family
	}{
		{action: identity.ActionJobReconcile, family: access.FamilyData},
		{action: identity.ActionJobCleanUp, family: access.FamilyData},
		{action: identity.ActionUnitRedact, family: access.FamilyData},
		{action: identity.ActionNamespaceManageAgentRuns, family: access.FamilyData},
		{action: identity.ActionNamespaceCleanUpItemKeys, family: access.FamilyData},
		{action: identity.ActionServerSweepArtifacts, family: access.FamilyOperator},
		{action: identity.ActionServerSweepBlobs, family: access.FamilyOperator},
		{action: identity.ActionServerSweepCheckpoints, family: access.FamilyOperator},
		{action: identity.ActionServerSweepSource, family: access.FamilyOperator},
		{action: identity.ActionServerSweepRegistry, family: access.FamilyOperator},
		{action: identity.ActionServerPruneNameLocks, family: access.FamilyOperator},
		{action: identity.ActionServerExpireTemporaryAdministrators, family: access.FamilyOperator},
		{action: identity.ActionServerSweepAgentReveals, family: access.FamilyOperator},
		{action: identity.ActionServerExpireGrants, family: access.FamilyOperator},
	}

	for _, tc := range checks {
		got, ok := access.FamilyOf(tc.action)
		if !ok || got != tc.family {
			t.Errorf("FamilyOf(%q) = (%q,%v), want (%q,true)", tc.action, got, ok, tc.family)
		}
	}
}

// inNamespaceArea reports whether a is an action of a namespace area: an
// action on a namespace, a unit, a job or a saved view.
func inNamespaceArea(a identity.Action) bool {
	for _, area := range []string{"namespace:", "unit:", "job:", "view:"} {
		if strings.HasPrefix(string(a), area) {
			return true
		}
	}

	return false
}

// TestNoServerGrantHoldsNamespaceAction checks that no role that a
// housekeeping principal holds on the installation holds an action of a
// namespace area. Such an action would stay allowed in each namespace after a
// revoke of the grant on that namespace.
func TestNoServerGrantHoldsNamespaceAction(t *testing.T) {
	t.Parallel()

	for _, p := range principal.HousekeepingPurposes() {
		if !p.ActsOnInstallation() {
			continue
		}

		r, ok := access.BuiltInRole(p.InstallationRole())
		if !ok {
			t.Fatalf("purpose %q: no built-in role %q", p.Name(), p.InstallationRole())
		}

		for _, a := range r.Actions {
			if inNamespaceArea(a) {
				t.Errorf("role %q on @server of purpose %q holds the namespace action %s", r.ID, p.Name(), a)
			}
		}
	}

	reveal, ok := access.BuiltInRole(access.RoleHousekeepingAgentRevealSweep)
	if !ok {
		t.Fatalf("no built-in role %q", access.RoleHousekeepingAgentRevealSweep)
	}

	want := []identity.Action{identity.ActionServerSweepAgentReveals}
	if !slices.Equal(reveal.Actions, want) {
		t.Fatalf("role %q actions = %v, want %v", reveal.ID, reveal.Actions, want)
	}
}
