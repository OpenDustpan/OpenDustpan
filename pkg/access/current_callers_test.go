package access_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
)

// oldCallers is a callers port that cannot tell an enabled caller.
type oldCallers struct{ access.Callers }

// TestCurrentCallersFailClosed checks that a decision about current callers
// refuses when the port cannot tell whether the caller is enabled.
func TestCurrentCallersFailClosed(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.person(t, "tina")
	f.grant(t, access.Subject{Kind: access.SubjectPrincipal, ID: "prn-tina"}, access.RoleViewer,
		identity.NamespaceObject("acme"))

	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Store: f.store, Callers: oldCallers{f.store}, Principals: f.store, Collections: nil, Units: nil, Now: nil,
	})
	if err != nil {
		t.Fatalf("authorizer: %v", err)
	}

	var tina identity.Principal
	tina.Subject, tina.Kind = "tina", identity.KindPerson
	read := func(ctx context.Context) error {
		return authz.Authorize(ctx, tina, identity.ActionNamespaceRead, identity.NamespaceObject("acme"))
	}

	if err := read(t.Context()); err != nil {
		t.Fatalf("control read: %v", err)
	}

	current := access.WithCurrentCallers(t.Context(), access.Maker{ID: "prn-tina", Subject: "tina"})
	if err := read(current); !errors.Is(err, access.ErrMissingDependency) {
		t.Fatalf("read of current callers = %v, want ErrMissingDependency", err)
	}
}
