package notify

import (
	"context"
	"testing"
)

// otherUnitObjects answers each read with a unit of another ID.
type otherUnitObjects struct{}

func (otherUnitObjects) FilterUnit(context.Context, Scope, string) (FilterUnit, error) {
	return FilterUnit{ID: "ws-other1", Tool: ToolOpenTofu, Reference: "", CollectionID: ""}, nil
}

func (otherUnitObjects) FilterReference(context.Context, Scope, ObjectEntry) (string, error) {
	return "", nil
}

// TestRouteUnitDropsAnotherUnit is the removal test of the check of the ID in
// routeUnit.get. Filter.Match checks the ID too, so this test calls the router
// layer alone: remove the check and get returns the unit of another ID.
func TestRouteUnitDropsAnotherUnit(t *testing.T) {
	t.Parallel()

	n := Notification{Scope: NewNamespaceScope("ns-shop", "shop"), ObjectID: "ws-network1"}
	f := Filter{Types: nil, Objects: nil, Tools: []string{ToolOpenTofu}, MinSeverity: 0}
	u := routeUnit{objects: otherUnitObjects{}, n: n, read: false, unit: FilterUnit{}}

	got, err := u.get(t.Context(), f)
	if err != nil {
		t.Fatalf("get = %v", err)
	}

	if got != (FilterUnit{}) {
		t.Fatalf("get = %+v, want no unit for an adapter that answers another ID", got)
	}
}
