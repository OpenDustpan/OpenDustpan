package dustpan

import (
	"context"
	"errors"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/limittest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// scopedReader is an authorizer whose grants give the scope.
type scopedReader struct{ scope identity.Scope }

func (scopedReader) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return nil
}

func (r scopedReader) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return r.scope, nil
}

// teamUnits gives the units ws-1 and ws-2 for each collection.
type teamUnits struct{}

func (teamUnits) CollectionUnitIDs(context.Context, identity.Object) ([]string, error) {
	return []string{"ws-1", "ws-2"}, nil
}

// threeDeleted is a reader of the deleted units ws-1, ws-2 and ws-3, or of the error err.
type threeDeleted struct {
	inventory.DeletedReader

	err error
}

func (d threeDeleted) ListDeletedUnits(_ context.Context, ns namespace.Name) ([]inventory.DeletedEntry, error) {
	out := make([]inventory.DeletedEntry, 3)
	for i, id := range []string{"1", "2", "3"} {
		out[i].Namespace, out[i].Tool, out[i].UnitID, out[i].Name = ns, "opentofu", "ws-"+id, "net-"+id
	}

	return out, d.err
}

// TestDeletedReadScopeUnderLimits proves that a limit takes the unit ws-2 out of what the
// grants give and adds no unit to it, and that the list of deleted units is refused when
// the server cannot ask the limits for each unit.
func TestDeletedReadScopeUnderLimits(t *testing.T) {
	t.Parallel()

	team := identity.CollectionObject("acme", "team-a").WithCollectionID("col-1")
	inTeam := identity.Scope{
		Namespaces: nil, Collections: []identity.Object{team}, Units: nil, Principals: nil,
	}
	reader := threeDeleted{DeletedReader: nil, err: nil}

	for name, tc := range map[string]struct {
		scope   identity.Scope
		deleted inventory.DeletedReader
		broken  string
		purged  string
		want    []string
		err     error
	}{
		"a grant on every object":   {identity.Every(), reader, "", "", []string{"ws-1", "ws-3"}, nil},
		"a grant on one collection": {inTeam, reader, "", "", []string{"ws-1"}, nil},
		"a limit with no answer":    {identity.Every(), reader, "opentofu:acme/net-3", "", nil, limittest.ErrBroken},
		"units that the server cannot read": {
			identity.Every(), threeDeleted{DeletedReader: nil, err: errDeletedRead}, "", "", nil, errDeletedRead,
		},
		"a unit purged during the read": {identity.Every(), reader, "", "opentofu:acme/net-1", []string{"ws-3"}, nil},
		"no reader":                     {identity.Every(), nil, "", "", nil, errNoDeletedReader},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var caller identity.Principal

			authz := limittest.New(t, scopedReader{scope: tc.scope}, limittest.Limit{
				InHidden: func(unit identity.Object) bool { return unit.UnitID() == "ws-2" },
				Policy: limittest.HideCollection(
					"unit:read",
				),
				Broken:  tc.broken,
				Purged:  tc.purged,
				Actions: []string{"unit:read"},
			}).Authorizer
			scope := deletedReadScope{authz: authz, units: teamUnits{}, deleted: tc.deleted}

			all, ids, err := scope.ReadableUnits(t.Context(), caller, "acme")
			if all || !slices.Equal(ids, tc.want) || !errors.Is(err, tc.err) {
				t.Errorf("readable = %t, %v, %v, want %v and %v", all, ids, err, tc.want, tc.err)
			}
		})
	}
}
