package access

import (
	"errors"
	"testing"
)

type (
	emptyGrants     struct{ GrantLookups }
	emptyRoles      struct{ RoleStore }
	emptyCallers    struct{ Callers }
	emptyPrincipals struct{ PrincipalNamespaces }
	emptySettings   struct{ Settings }
)

// TestOpenGroupProtectedFailsClosed sends each failure straight to the step
// that reads the protection of a group. The cover check that runs after it
// refuses too, so a request cannot show the loss of this layer.
func TestOpenGroupProtectedFailsClosed(t *testing.T) {
	t.Parallel()

	ports := new(Service)
	ports.reach.Grants, ports.reach.Roles = emptyGrants{GrantLookups: nil}, emptyRoles{RoleStore: nil}
	ports.reach.Callers, ports.reach.Principals = emptyCallers{Callers: nil}, emptyPrincipals{PrincipalNamespaces: nil}
	ports.reach.Settings = emptySettings{Settings: nil}

	none := new(Service)

	missing := none.reachReady()
	if missing == nil {
		t.Fatal("a service with no reach ports is ready")
	}

	for _, tt := range []struct {
		name string
		svc  *Service
		want error
	}{
		{name: "no reach ports", svc: none, want: ErrMissingDependency},
		{name: "a failed read", svc: ports, want: ErrInvalid},
	} {
		// The empty ID fails in the read of the reach, before any port.
		protected, err := tt.svc.openGroupProtected(t.Context(), "")
		if !protected || !errors.Is(err, ErrEscalation) || !errors.Is(err, tt.want) {
			t.Errorf("%s: protected = %t, err = %v, want true and %v", tt.name, protected, err, tt.want)
		}
	}

	var refusal *principalReachError
	if _, err := none.openGroupProtected(t.Context(), "grp-a"); !errors.As(err, &refusal) ||
		refusal.cause == nil || refusal.cause.Error() != missing.Error() {
		t.Errorf("no reach ports: refusal = %+v, want the cause %v from the check of the ports", refusal, missing)
	}
}
