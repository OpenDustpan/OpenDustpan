package access_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/identity/identitytest"
)

// TestNoHardCodedGrantLeft proves that the Authorizer has no rule in code that
// gives an action to a subject. With no stored grant, each principal is
// denied each action on a unit, a namespace and the server: a stored person,
// and a principal in the form of the removed namespace service principal.
// Only the self actions, which every signed-in principal holds, and the
// administrator flag are outside this test.
func TestNoHardCodedGrantLeft(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	person := f.person(t, "user:nobody")
	reserved := identitytest.ReservedPrincipal("acme")

	objects := []identity.Object{
		unitObject(t, "acme", "proj/dev"), identity.NamespaceObject("acme"), identity.ServerObject(),
	}

	for _, p := range []identity.Principal{person, reserved} {
		for _, action := range identity.Actions() {
			if family, _ := access.FamilyOf(action); family == access.FamilySelf {
				continue
			}

			for _, obj := range objects {
				err := f.authz.Authorize(t.Context(), p, action, obj)
				if !errors.Is(err, identity.ErrDenied) {
					t.Errorf("%s %s on %s with no stored grant = %v, want ErrDenied",
						p.Subject, action, obj.String(), err)
				}
			}
		}
	}
}
