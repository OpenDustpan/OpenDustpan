package access_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestCancelOnTheNamespaceNeedsANamespaceGrant proves, with the stored grants,
// what the cancel of a damaged job of a deleted unit relies on: job:cancel on
// the namespace passes with a role on the namespace only. A role on a unit of
// the namespace does not give it.
func TestCancelOnTheNamespaceNeedsANamespaceGrant(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	acme := identity.NamespaceObject("acme")
	unit := f.unit(t, unitObject(t, "acme", "shop/prod"))

	wide, narrow, none := f.person(t, "wide"), f.person(t, "narrow"), f.person(t, "none")
	f.grant(t, prn("wide"), access.RoleAdmin, acme)
	f.grant(t, prn("narrow"), access.RoleAdmin, unit)

	for _, action := range []identity.Action{identity.ActionJobRead, identity.ActionJobCancel} {
		if err := f.authz.Authorize(t.Context(), wide, action, acme); err != nil {
			t.Errorf("%s on the namespace with a role on it = %v, want nil", action, err)
		}

		// The role on the unit is live, so the refusal is about the object.
		if err := f.authz.Authorize(t.Context(), narrow, action, unit); err != nil {
			t.Errorf("%s on the unit with a role on it = %v, want nil", action, err)
		}

		for _, p := range []identity.Principal{narrow, none} {
			if err := f.authz.Authorize(t.Context(), p, action, acme); err == nil {
				t.Errorf("%s allowed %s on the namespace, want a refusal", p.Subject, action)
			}
		}
	}
}
