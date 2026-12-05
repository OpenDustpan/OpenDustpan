package access

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// This file is in package access because it calls the unexported functions
// unitStates and reviewEntry, which the public Review method joins with the
// page read.

// unitRefStore is a ReviewStore that records the references of ReviewUnits and
// answers with units, whatever the namespace of a reference is. It models a
// store with no namespace predicate.
type unitRefStore struct {
	ReviewStore

	asked  []UnitRef
	answer map[UnitRef]UnitState
}

func (s *unitRefStore) ReviewUnits(_ context.Context, units []UnitRef) (map[UnitRef]UnitState, error) {
	s.asked = append(s.asked, units...)

	return s.answer, nil
}

func reviewUnitObject(t *testing.T, ns namespace.Name, name, id string) identity.Object {
	t.Helper()

	obj, err := identity.UnitObject("pulumi", ns, name)
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	return obj.WithUnitID(id)
}

func unitGrantRow(obj identity.Object) ReviewRow {
	var row ReviewRow

	row.Grant.Object = obj
	row.Grant.Role = RoleAdmin

	return row
}

// Layer: unitStates. The service asks for each unit in the namespace of the
// object of its grant.
func TestUnitStatesAskInTheNamespaceOfTheGrant(t *testing.T) {
	t.Parallel()

	rows := []ReviewRow{
		unitGrantRow(reviewUnitObject(t, "acme", "web/prod", "stk-1")),
		unitGrantRow(reviewUnitObject(t, "beta", "db/prod", "stk-2")),
	}
	store := new(unitRefStore)
	store.answer = map[UnitRef]UnitState{}

	if _, err := new(Service).unitStates(t.Context(), store, rows); err != nil {
		t.Fatalf("unitStates: %v", err)
	}

	want := []UnitRef{{ID: "stk-1", Namespace: "acme"}, {ID: "stk-2", Namespace: "beta"}}
	if len(store.asked) != len(want) || store.asked[0] != want[0] || store.asked[1] != want[1] {
		t.Fatalf("ReviewUnits asked %v, want %v", store.asked, want)
	}
}

// Layer: the key of the states. One page has the same ID in two namespaces:
// the grant in acme finds the unit of acme, and the grant in other finds no unit,
// because the states are keyed by the reference and not by the ID.
func TestReviewEntryFindsTheUnitOfItsOwnNamespaceByReference(t *testing.T) {
	t.Parallel()

	own := reviewUnitObject(t, "acme", "web/prod", "stk-web")
	inOther := reviewUnitObject(t, "other", "gone/old", "stk-web")
	states := map[UnitRef]UnitState{{ID: "stk-web", Namespace: "acme"}: {Object: own, Deleted: false}}

	var q ReviewQuery

	if got := reviewEntry(q, unitGrantRow(own), states, nil); got.ObjectState != ObjectLive {
		t.Fatalf("grant in acme: state = %v, want live", got.ObjectState)
	}

	got := reviewEntry(q, unitGrantRow(inOther), states, nil)
	if got.ObjectState != ObjectPurged || got.Row.Grant.Object.String() != "pulumi:other/gone/old" {
		t.Fatalf("grant in other: %v %s, want purged, with the object of the grant",
			got.ObjectState, got.Row.Grant.Object)
	}
}

// Layer: reviewEntry, as if the store had no namespace predicate. A store that
// returns a unit of another namespace under the reference of a grant must not
// show the name of that unit: the row shows no unit, and keeps the object of the
// grant. The check of the namespace is the only guard here, because the key
// is the reference of the grant already.
func TestReviewEntryDropsUnitOfAnotherNamespace(t *testing.T) {
	t.Parallel()

	for _, ns := range []namespace.Name{"beta", "ACME", "acm", "acme-x"} {
		foreign := reviewUnitObject(t, ns, "secret/prod", "stk-2")
		grantObj := reviewUnitObject(t, "acme", "gone/old", "stk-2")
		states := map[UnitRef]UnitState{{ID: "stk-2", Namespace: "acme"}: {Object: foreign, Deleted: false}}

		var q ReviewQuery

		bad := reviewEntry(q, unitGrantRow(grantObj), states, nil)
		if bad.ObjectState != ObjectPurged {
			t.Fatalf("unit of namespace %q: state = %v, want purged", ns, bad.ObjectState)
		}

		if got := bad.Row.Grant.Object.String(); got != "pulumi:acme/gone/old" {
			t.Fatalf("unit of namespace %q: object = %s, want the object of the grant", ns, got)
		}
	}
}
