package access_test

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
)

// personRoles returns the built-in roles that this file checks: each role that
// a person can get, and the two ceiling roles of the agent.
func personRoles() []string {
	return []string{
		access.RoleViewer, access.RoleAuditor, access.RoleSecretViewer, access.RolePlanner, access.RoleWriter,
		access.RoleMaintainer, access.RoleAdmin, access.RoleInstallationOperator, access.RoleAccountAdministrator,
		access.RoleSiteAdministrator, access.RoleTokenManager, access.RoleFreezeBreaker,
		access.RoleAgentToolsRead, access.RoleAgentTools,
	}
}

// TestBlueprintAndModelConnectionRoles pins which built-in roles hold the
// blueprint actions and the action of the model connection. A role that is not
// in the list of an action must not hold it.
func TestBlueprintAndModelConnectionRoles(t *testing.T) {
	t.Parallel()

	namespaceAdmins := []string{access.RoleAdmin, access.RoleAccountAdministrator, access.RoleSiteAdministrator}

	cases := []struct {
		action  identity.Action
		holders []string
	}{
		{identity.ActionBlueprintRead, append([]string{
			access.RoleViewer, access.RoleAuditor, access.RoleSecretViewer, access.RolePlanner, access.RoleWriter,
			access.RoleMaintainer, access.RoleAgentToolsRead,
		}, namespaceAdmins...)},
		{identity.ActionBlueprintPublish, namespaceAdmins},
		{identity.ActionBlueprintRetire, namespaceAdmins},
		{identity.ActionServerManageAgent, []string{access.RoleInstallationOperator, access.RoleSiteAdministrator}},
	}

	for _, tc := range cases {
		for _, id := range personRoles() {
			t.Run(string(tc.action)+"/"+id, func(t *testing.T) {
				t.Parallel()

				role, ok := access.BuiltInRole(id)
				if !ok {
					t.Fatalf("no built-in role %q", id)
				}

				if got, want := role.Has(tc.action), slices.Contains(tc.holders, id); got != want {
					t.Errorf("%s holds %s = %t, want %t", id, tc.action, got, want)
				}
			})
		}
	}
}

// TestBlueprintReadFollowsUnitRead proves the rule for every built-in role: a
// role holds blueprint:read when it holds unit:read, and only then.
func TestBlueprintReadFollowsUnitRead(t *testing.T) {
	t.Parallel()

	for _, role := range access.BuiltInRoles() {
		if got, want := role.Has(identity.ActionBlueprintRead), role.Has(identity.ActionUnitRead); got != want {
			t.Errorf("%s holds blueprint:read = %t and unit:read = %t, want both or none", role.ID, got, want)
		}
	}
}

// TestBlueprintAndModelConnectionScope checks the authorizer with real grants:
// a namespace grant gives the blueprint actions in its namespace only, and
// never the model connection of the installation. An operator gets the model
// connection and no blueprint.
func TestBlueprintAndModelConnectionScope(t *testing.T) {
	t.Parallel()

	const (
		read    = identity.ActionBlueprintRead
		publish = identity.ActionBlueprintPublish
		retire  = identity.ActionBlueprintRetire
		connect = identity.ActionServerManageAgent
	)

	f := newFixture(t)
	acme, other := identity.NamespaceObject("acme"), identity.NamespaceObject("other")
	server := identity.ServerObject()

	viewer, nsAdmin := f.person(t, "viewer"), f.person(t, "nsadmin")
	operator, site := f.person(t, "operator"), f.person(t, "site")
	nobody := f.person(t, "nobody")

	f.grant(t, prn("viewer"), access.RoleViewer, acme)
	f.grant(t, prn("nsadmin"), access.RoleAdmin, acme)
	f.grant(t, prn("operator"), access.RoleInstallationOperator, server)
	f.grant(t, prn("site"), access.RoleSiteAdministrator, server)

	assertChecks(t, f.authz, viewer, []check{
		{
			acme,
			read,
			true,
		},
		{acme, publish, false},
		{acme, retire, false},
		{other, read, false},
		{server, connect, false},
	})
	assertChecks(t, f.authz, nsAdmin, []check{
		{acme, read, true},
		{acme, publish, true},
		{acme, retire, true},
		{other, read, false},
		{other, publish, false},
		{other, retire, false},
		{server, connect, false},
		{acme, connect, false},
	})
	assertChecks(t, f.authz, operator, []check{
		{server, connect, true}, {acme, read, false}, {acme, publish, false}, {acme, retire, false},
	})
	assertChecks(t, f.authz, site, []check{
		{server, connect, true}, {acme, read, true}, {acme, publish, true}, {acme, retire, true},
	})
	assertChecks(t, f.authz, nobody, []check{
		{server, connect, false}, {acme, read, false}, {acme, publish, false}, {acme, retire, false},
	})
}

// TestCustomRoleHoldsTheServedActions proves that a custom role takes each
// action of the blueprint routes and of the model connection.
func TestCustomRoleHoldsTheServedActions(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	want := []identity.Action{
		identity.ActionBlueprintRead, identity.ActionBlueprintPublish, identity.ActionBlueprintRetire,
		identity.ActionServerManageAgent,
	}

	role := f.customRole(t, want...)
	for _, action := range want {
		if !role.Has(action) {
			t.Errorf("the custom role holds %v, want %s in it", role.Actions, action)
		}
	}
}
