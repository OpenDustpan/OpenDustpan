package access_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestGrantIDOfAnAction proves that the authorizer names the grant that gives an action on a
// namespace, and names none for an action that no grant gives, for an
// administrator and for a reserved subject.
func TestGrantIDOfAnAction(t *testing.T) {
	t.Parallel()

	acme := identity.NamespaceObject("acme")

	for _, tc := range []struct {
		name   string
		on     identity.Object
		action identity.Action
		change func(p *identity.Principal)
		named  bool
	}{
		{"a grant on the namespace", acme, identity.ActionNamespaceRead, nil, true},
		{"a grant on the installation", identity.ServerObject(), identity.ActionNamespaceRead, nil, true},
		{"a grant on another namespace", identity.NamespaceObject("beta"), identity.ActionNamespaceRead, nil, false},
		{"an action that the role does not have", acme, identity.ActionUnitWrite, nil, false},
		{
			"an administrator", acme, identity.ActionNamespaceRead,
			func(p *identity.Principal) { p.Admin = true }, false,
		},
		{
			"a reserved subject", acme, identity.ActionNamespaceRead,
			func(p *identity.Principal) { p.Subject = identity.NamespaceServiceSubject("acme") }, false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			p := f.person(t, "dave")
			f.grant(t, prn("dave"), access.RoleViewer, tc.on)

			if tc.change != nil {
				tc.change(&p)
			}

			id, err := f.authz.GrantID(t.Context(), p, tc.action, acme)
			if err != nil || (id != "") != tc.named || (tc.named && !access.ValidGrantID(id)) {
				t.Fatalf("GrantID = %q, %v; want an ID: %t", id, err, tc.named)
			}
		})
	}
}
