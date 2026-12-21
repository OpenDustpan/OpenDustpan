package access_test

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
)

func TestRoleApprovedReach(t *testing.T) {
	t.Parallel()

	const token = identity.ActionPrincipalManageTokens

	obj := identity.NamespaceObject("acme")
	want := []access.HeldAction{{Action: token, Object: obj}}

	var role access.Role

	role.Actions = []identity.Action{
		identity.ActionNamespaceManagePrincipalTokens, token, identity.ActionServerManageAccess,
		"principal:manage-tokens-extra", identity.ActionNamespaceRead, token,
	}
	before := slices.Clone(role.Actions)
	got := access.RoleApprovedReach(role, obj)

	if !slices.Equal(got, want) {
		t.Fatalf("mixed role gives %v, want %v", got, want)
	}

	if !slices.Equal(role.Actions, before) {
		t.Fatalf("role actions changed to %v", role.Actions)
	}

	got[0].Object = identity.ServerObject()
	slices.Reverse(role.Actions)

	if again := access.RoleApprovedReach(role, obj); !slices.Equal(again, want) {
		t.Errorf("reversed role gives %v, want %v", again, want)
	}

	role.Actions = nil

	if empty := access.RoleApprovedReach(role, obj); empty != nil {
		t.Errorf("empty role gives %v, want nil", empty)
	}
}

func TestRoleApprovedReachBuiltIns(t *testing.T) {
	t.Parallel()

	server := identity.ServerObject()
	principal := identity.PrincipalObject("prn-svc")

	for _, tc := range []struct {
		id   string
		obj  identity.Object
		want []access.HeldAction
	}{
		{access.RoleViewer, server, nil},
		{access.RoleAdmin, identity.NamespaceObject("acme"), nil},
		{access.RoleHousekeepingGrantExpiry, server, nil},
		{access.RoleSiteAdministrator, server, []access.HeldAction{{Action: identity.ActionPrincipalManageTokens, Object: server}}},
		{access.RoleTokenManager, principal, []access.HeldAction{{Action: identity.ActionPrincipalManageTokens, Object: principal}}},
	} {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()

			role, ok := access.BuiltInRole(tc.id)
			if !ok {
				t.Fatalf("missing role %s", tc.id)
			}

			got := access.RoleApprovedReach(role, tc.obj)
			if (got == nil) != (tc.want == nil) || !slices.Equal(got, tc.want) {
				t.Errorf("got %#v, want %#v", got, tc.want)
			}
		})
	}
}
