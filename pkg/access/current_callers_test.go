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

// errEnabledCallersDown is the error of failingEnabledCallers.
var errEnabledCallersDown = errors.New("callers down")

// failingEnabledCallers is a callers port where only the read of an enabled caller
// fails.
type failingEnabledCallers struct{ access.Callers }

func (failingEnabledCallers) EnabledSubjectsOf(context.Context, string) ([]access.Subject, error) {
	return nil, errEnabledCallersDown
}

// TestCurrentCallersFailClosed checks that a decision about current callers
// refuses when the port cannot tell whether the caller is enabled. SubjectsOf
// of each port still answers, so a fallback to it would allow the read.
func TestCurrentCallersFailClosed(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.person(t, "tina")
	f.grant(t, access.Subject{Kind: access.SubjectPrincipal, ID: "prn-tina"}, access.RoleViewer,
		identity.NamespaceObject("acme"))

	var tina identity.Principal
	tina.Subject, tina.Kind = "tina", identity.KindPerson
	current := access.WithCurrentCallers(t.Context(), access.Maker{ID: "prn-tina", Subject: "tina"})

	for _, tc := range []struct {
		name    string
		callers access.Callers
		want    error
	}{
		{"no method", oldCallers{f.store}, access.ErrMissingDependency},
		{"store error", failingEnabledCallers{f.store}, errEnabledCallersDown},
	} {
		authz, err := access.NewAuthorizer(access.AuthorizerConfig{
			Store: f.store, Callers: tc.callers, Principals: f.store, Collections: nil, Units: nil, Now: nil,
		})
		if err != nil {
			t.Fatalf("%s: authorizer: %v", tc.name, err)
		}

		read := func(ctx context.Context) error {
			return authz.Authorize(ctx, tina, identity.ActionNamespaceRead, identity.NamespaceObject("acme"))
		}

		if err := read(t.Context()); err != nil {
			t.Fatalf("%s: control read: %v", tc.name, err)
		}

		if err := read(current); !errors.Is(err, tc.want) {
			t.Fatalf("%s: read of current callers = %v, want %v", tc.name, err, tc.want)
		}
	}
}
