package access_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// objectLimits refuses the actions of refused, by the text form of the object and
// the action. err is the answer to every other question.
type objectLimits struct {
	refused map[string]bool
	err     error
}

func (l objectLimits) ProbeLimits(
	_ context.Context, _ identity.Principal, action identity.Action, obj identity.Object,
) error {
	if l.refused[obj.String()+" "+string(action)] {
		return identity.ErrDenied
	}

	return l.err
}

// scopeLister lists scope and allows nothing else.
type scopeLister struct{ scope identity.Scope }

func (scopeLister) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return identity.ErrDenied
}

func (l scopeLister) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return l.scope, nil
}

// TestObjectsUnderAccessLimits proves that a page of the objects of a caller names no
// object that an access limit refuses, for the action of the page or for the read of the
// object, and that a limit that cannot be read fails the page.
func TestObjectsUnderAccessLimits(t *testing.T) {
	t.Parallel()

	acme, globex := identity.NamespaceObject("acme"), identity.NamespaceObject("globex")
	prod := identity.CollectionObject("globex", "prod")
	named := identity.Scope{
		Namespaces: []identity.Object{acme, globex}, Collections: []identity.Object{prod}, Units: nil, Principals: nil,
	}

	for name, tc := range map[string]struct {
		limits   objectLimits
		scope    identity.Scope
		want     []identity.Object
		excluded []namespace.Name
		fails    bool
	}{
		"no limit": {
			objectLimits{refused: nil, err: nil}, named, []identity.Object{acme, globex, prod}, nil, false,
		},
		"a limit on the action": {
			objectLimits{refused: map[string]bool{acme.String() + " unit:read": true}, err: nil},
			named,
			[]identity.Object{globex, prod},
			nil, false,
		},
		"a limit on the read of the namespace": {
			objectLimits{refused: map[string]bool{acme.String() + " namespace:read": true}, err: nil},
			named,
			[]identity.Object{globex, prod},
			nil, false,
		},
		"a limit on the read of the collection": {
			objectLimits{refused: map[string]bool{prod.String() + " collection:read": true}, err: nil},
			named,
			[]identity.Object{acme, globex},
			nil, false,
		},
		"every object, one name hidden": {
			objectLimits{refused: map[string]bool{acme.String() + " namespace:read": true}, err: nil},
			identity.Every("acme", "globex"), nil,
			[]namespace.Name{"globex"},
			false,
		},
		"the limits fail for a named scope": {
			objectLimits{refused: nil, err: errLimitStore}, named, nil, nil, true,
		},
		"the limits fail for a left-out name": {
			objectLimits{refused: nil, err: errLimitStore}, identity.Every("acme"), nil, nil, true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			root := f.person(t, "root")
			f.svc.SetAccessLimits(tc.limits)

			page, err := f.svc.Objects(t.Context(), scopeLister{scope: tc.scope}, root, access.ObjectsRequest{
				Kind: access.ObjectUnit, Action: identity.ActionUnitRead, Cursor: "", Limit: 0,
			})
			if tc.fails {
				if !errors.Is(err, errLimitStore) || len(page.Objects) != 0 || len(page.Excluded) != 0 {
					t.Fatalf("Objects() = %+v, %v, want no name and the failure", page, err)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			checkObjectsPage(t, page, tc.want, tc.excluded)
		})
	}
}

// checkObjectsPage checks the objects, the total and the left-out names of page.
func checkObjectsPage(t *testing.T, page access.ObjectsPage, want []identity.Object, excluded []namespace.Name) {
	t.Helper()

	if !slices.Equal(page.Objects, want) || page.Total != int64(len(want)) {
		t.Errorf("objects = %v, total %d, want %v", page.Objects, page.Total, want)
	}

	if !slices.Equal(page.Excluded, excluded) {
		t.Errorf("excluded = %v, want %v", page.Excluded, excluded)
	}
}
