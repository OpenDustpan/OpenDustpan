package access_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestGrantRoleReference(t *testing.T) {
	t.Parallel()

	server := identity.ServerObject()
	for _, tc := range []struct {
		role string
		want []access.HeldAction
	}{
		{access.RoleSiteAdministrator, []access.HeldAction{{Action: identity.ActionPrincipalManageTokens, Object: server}}},
		{access.RoleViewer, nil},
	} {
		t.Run(tc.role, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.person(t, "bob")
			in := access.GrantInput{ExpiresAt: nil, Object: server, Role: tc.role, Subject: prn("bob")}
			checkRoleReference(t, hiddenReachService(t, f), in, tc.want)
		})
	}
}

func checkRoleReference(t *testing.T, svc *access.Service, in access.GrantInput, want []access.HeldAction) {
	t.Helper()

	ref, err := svc.GrantWithReferenceForTest(t.Context(), testEntry(), admin(), in)
	if err != nil || ref == nil {
		t.Fatalf("grant %s has no reference or failed: %v", in.Role, err)
	}

	if got, fromRole := ref.RoleReachForTest(); !fromRole || !slices.Equal(got, want) {
		t.Fatalf("reach = %v, from role = %t, want %v from role", got, fromRole, want)
	}
}

func grantAfterRoleChange(t *testing.T, obj identity.Object) (*fixture, *access.Service, access.GrantInput) {
	t.Helper()

	f := newFixture(t)
	f.person(t, "bob")
	role := f.customRole(t, identity.ActionUnitRead)
	svc, _, _ := racingService(t, f, once(func() {
		updated := role
		updated.Actions = []identity.Action{identity.ActionUnitRead, identity.ActionPrincipalManageTokens}
		e := storetest.ServerChange(time.Unix(1, 0), "role:"+role.ID)
		if err := f.store.UpdateRole(t.Context(), updated, e, nil); err != nil {
			t.Errorf("racing role update: %v", err)
		}
	}))

	return f, svc, access.GrantInput{ExpiresAt: nil, Object: obj, Role: role.ID, Subject: prn("bob")}
}

func TestGrantRoleReferenceRefusesNamespaceDelegation(t *testing.T) {
	t.Parallel()

	f, svc, in := grantAfterRoleChange(t, identity.NamespaceObject("acme"))
	ref, err := svc.GrantWithReferenceForTest(t.Context(), testEntry(), admin(), in)
	if !errors.Is(err, access.ErrInvalid) || ref != nil {
		t.Fatalf(
			"namespace delegation has reference = %t, error = %v, want no reference and ErrInvalid",
			ref != nil,
			err,
		)
	}

	grants, err := f.store.GrantsOf(t.Context(), in.Subject)
	if err != nil || len(grants) != 0 {
		t.Fatalf("grants = %d, error = %v, want no grants", len(grants), err)
	}
}

func TestGrantRoleReferenceNamespaceTokenManagement(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.person(t, "bob")
	role := f.customRole(t, identity.ActionNamespaceManagePrincipalTokens)
	in := access.GrantInput{
		ExpiresAt: nil, Object: identity.NamespaceObject("acme"), Role: role.ID, Subject: prn("bob"),
	}
	checkRoleReference(t, f.svc, in, nil)
}

func TestGrantRoleReferenceUsesTransactionRole(t *testing.T) {
	t.Parallel()

	obj := identity.ServerObject()
	_, svc, in := grantAfterRoleChange(t, obj)
	checkRoleReference(t, svc, in, []access.HeldAction{{Action: identity.ActionPrincipalManageTokens, Object: obj}})
}

func TestGrantAdminDelegationHasNoReference(t *testing.T) {
	t.Parallel()

	f, _ := coverFixture(t)
	in := access.GrantInput{
		ExpiresAt: nil, Object: identity.PrincipalObject("prn-svc-ops"),
		Role: access.RoleTokenManager, Subject: prn("bob"),
	}

	ref, err := hiddenReachService(t, f).GrantWithReferenceForTest(t.Context(), testEntry(), admin(), in)
	if err != nil {
		t.Fatalf("grant token-manager: %v", err)
	}

	if ref != nil {
		t.Fatal("administrator grant on a principal returned a reference")
	}
}

func TestGrantDuplicateDiscardsRoleReference(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.person(t, "bob")
	in := access.GrantInput{
		ExpiresAt: nil, Object: identity.ServerObject(), Role: access.RoleSiteAdministrator, Subject: prn("bob"),
	}
	f.grant(t, in.Subject, in.Role, in.Object)

	ref, err := f.svc.GrantWithReferenceForTest(t.Context(), testEntry(), admin(), in)
	if !errors.Is(err, access.ErrAlreadyExists) || ref != nil {
		t.Fatalf(
			"duplicate grant has reference = %t, error = %v, want no reference and ErrAlreadyExists",
			ref != nil,
			err,
		)
	}
}
