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
	answer map[string]UnitState
}

func (s *unitRefStore) ReviewUnits(_ context.Context, units []UnitRef) (map[string]UnitState, error) {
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
	store.answer = map[string]UnitState{}

	if _, err := new(Service).unitStates(t.Context(), store, rows); err != nil {
		t.Fatalf("unitStates: %v", err)
	}

	want := []UnitRef{{ID: "stk-1", Namespace: "acme"}, {ID: "stk-2", Namespace: "beta"}}
	if len(store.asked) != len(want) || store.asked[0] != want[0] || store.asked[1] != want[1] {
		t.Fatalf("ReviewUnits asked %v, want %v", store.asked, want)
	}
}

// Layer: reviewEntry, as if the store had no namespace predicate. A store that
// returns a unit of another namespace for the ID of a grant must not show the
// name of that unit: the row shows no unit, and keeps the object of the grant.
func TestReviewEntryDropsUnitOfAnotherNamespace(t *testing.T) {
	t.Parallel()

	own := reviewUnitObject(t, "acme", "web/prod", "stk-1")
	foreign := reviewUnitObject(t, "beta", "secret/prod", "stk-2")

	// The grant names the ID stk-2 in acme. The leaky store answers with the unit of beta.
	grantObj := reviewUnitObject(t, "acme", "gone/old", "stk-2")

	states := map[string]UnitState{
		"stk-1": {Object: own, Deleted: false},
		"stk-2": {Object: foreign, Deleted: false},
	}

	var q ReviewQuery

	good := reviewEntry(q, unitGrantRow(own), states, nil)
	if good.ObjectState != ObjectLive || good.Row.Grant.Object.String() != "pulumi:acme/web/prod" {
		t.Fatalf("own unit = %v %s, want live pulumi:acme/web/prod", good.ObjectState, good.Row.Grant.Object)
	}

	bad := reviewEntry(q, unitGrantRow(grantObj), states, nil)
	if bad.ObjectState != ObjectPurged {
		t.Fatalf("unit of another namespace: state = %v, want purged", bad.ObjectState)
	}

	if got := bad.Row.Grant.Object.String(); got != "pulumi:acme/gone/old" {
		t.Fatalf("object = %s, want the object of the grant, with no name from beta", got)
	}
}
