package access_test

import (
	"errors"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestDeleteForcedIsNotGrantedBelowAdmin proves that no built-in role below
// admin holds unit:delete-forced, and that a granter without the action cannot
// give a role that holds it: neither the built-in admin role nor a custom role
// with only that action. A namespace admin, who holds it, can give both.
func TestDeleteForcedIsNotGrantedBelowAdmin(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	maintainer := f.person(t, "maintainer")
	nsAdmin := f.person(t, "nsadmin")
	f.person(t, "target")

	ns := identity.NamespaceObject("acme")
	f.grant(t, prn("maintainer"), access.RoleMaintainer, ns)
	f.grant(t, prn("nsadmin"), access.RoleAdmin, ns)

	for _, id := range []string{access.RoleViewer, access.RoleWriter, access.RoleMaintainer} {
		r, err := f.svc.GetRole(ctx, id)
		if err != nil {
			t.Fatalf("get role %s: %v", id, err)
		}

		if slices.Contains(r.Actions, identity.ActionUnitDeleteForced) {
			t.Errorf("built-in role %s holds %s, want only admin and up", id, identity.ActionUnitDeleteForced)
		}
	}

	override, err := f.svc.CreateRole(ctx, testEntry(), admin(), access.RoleInput{
		Name: "stack-remover", Description: "Deletes stacks with resources",
		Actions: []identity.Action{identity.ActionUnitDeleteForced},
	})
	if err != nil {
		t.Fatalf("create role: %v", err)
	}

	// The maintainer may manage access too, so that only the escalation rule
	// can refuse its grants.
	granter, err := f.svc.CreateRole(ctx, testEntry(), admin(), access.RoleInput{
		Name: "access-manager", Description: "Manages access",
		Actions: []identity.Action{identity.ActionNamespaceManageAccess},
	})
	if err != nil {
		t.Fatalf("create role: %v", err)
	}

	f.grant(t, prn("maintainer"), granter.ID, ns)

	for _, role := range []string{access.RoleAdmin, override.ID} {
		_, grantErr := f.svc.Grant(ctx, testEntry(), maintainer, access.GrantInput{
			ExpiresAt: nil, Object: ns, Role: role, Subject: prn("target"),
		})
		if !errors.Is(grantErr, access.ErrEscalation) {
			t.Fatalf("maintainer gives role %s = %v, want ErrEscalation", role, grantErr)
		}
	}

	// The custom role holds the override only, so no other rule refuses it:
	// the refusal names the action that the maintainer does not hold.
	_, err = f.svc.Grant(ctx, testEntry(), maintainer, access.GrantInput{
		ExpiresAt: nil, Object: ns, Role: override.ID, Subject: prn("target"),
	})

	refusal, ok := errors.AsType[access.ReachRefusal](err)
	if !ok {
		t.Fatalf("maintainer gives role %s = %v, want the missing actions", override.ID, err)
	}

	if missing := refusal.MissingActions(); len(missing) != 1 || missing[0].Action != identity.ActionUnitDeleteForced {
		t.Fatalf("missing actions = %v, want only %s", missing, identity.ActionUnitDeleteForced)
	}

	_, err = f.svc.Grant(ctx, testEntry(), nsAdmin, access.GrantInput{
		ExpiresAt: nil, Object: ns, Role: override.ID, Subject: prn("target"),
	})
	if err != nil {
		t.Fatalf("namespace admin gives role %s = %v, want nil", override.ID, err)
	}
}
