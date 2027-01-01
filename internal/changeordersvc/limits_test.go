package changeordersvc_test

import (
	"errors"
	"log/slog"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/changeordersvc"
	"opendustpan.org/opendustpan/internal/limittest"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// limited returns the service of e under a limit that hides the unit net-2. The engine
// fails for the object broken, and the unit purged no longer exists.
func (e *env) limited(t *testing.T, broken, purged string) *changeordersvc.Service {
	t.Helper()

	svc, err := changeordersvc.NewService(changeordersvc.Config{
		Store: e.store, Namespaces: fakeNamespaces{}, Units: e.units, People: e.people,
		Authorizer: limittest.New(t, e.authz, limittest.Limit{
			InHidden: func(unit identity.Object) bool { return unit.UnitID() == "ws-2" },
			Policy:   limittest.HideCollection("changeorder:read"), Broken: broken, Purged: purged,
			Actions: []string{"changeorder:read", "namespace:read"},
		}).Authorizer,
		Denials: e.denials, Now: e.now.Now, Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	return svc
}

// filterOf returns the filter of the first page of ns.
func filterOf(ns namespace.Name) changeorder.Filter {
	return changeorder.Filter{Namespace: ns, States: nil, Unit: "", Author: "", PageSize: 0, PageToken: ""}
}

// TestListHidesAnOrderOfALimitedUnit proves that the list leaves out each change order
// that holds a unit whose read an access limit forbids, also next to a unit that the
// caller can read, for a grant on the namespace and for a grant on each unit.
func TestListHidesAnOrderOfALimitedUnit(t *testing.T) {
	t.Parallel()

	for _, byUnit := range []bool{false, true} {
		e := newEnv(t)
		first := e.create(t, "ws-1")
		e.create(t, "ws-1", "ws-2")
		e.create(t, "ws-2")
		last := e.create(t, "ws-3")

		if byUnit {
			e.authz.revoke("alice", identity.ActionChangeOrderRead, identity.NamespaceObject("acme"))
			e.authz.grant("alice", identity.ActionChangeOrderRead,
				unitObject(t, "ws-1", "net-1"), unitObject(t, "ws-2", "net-2"), unitObject(t, "ws-3", "net-3"))
		}

		got, err := e.limited(t, "", "").List(t.Context(), person("alice"), filterOf("acme"))
		if err != nil {
			t.Fatalf("grant on each unit = %t: List: %v", byUnit, err)
		}

		ids := make([]changeorder.ID, 0, len(got.Orders))
		for i := range got.Orders {
			ids = append(ids, got.Orders[i].ID())
		}

		if want := []changeorder.ID{first.ID(), last.ID()}; !slices.Equal(ids, want) || got.LeftOut != 2 {
			t.Errorf("grant on each unit = %t: orders %v, left out %d, want %v and 2", byUnit, ids, got.LeftOut, want)
		}
	}
}

// TestListFailsClosedOnALimitWithNoAnswer proves that the list gives no change order when
// the server cannot ask the access limits for one unit.
func TestListFailsClosedOnALimitWithNoAnswer(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	e.create(t, "ws-1")
	e.create(t, "ws-3")

	got, err := e.limited(t, "opentofu:acme/net-3", "").List(t.Context(), person("alice"), filterOf("acme"))
	if !errors.Is(err, limittest.ErrBroken) || len(got.Orders) != 0 || got.LeftOut != 0 {
		t.Errorf("List = %d orders, left out %d, %v, want nothing and the error", len(got.Orders), got.LeftOut, err)
	}
}

// TestListLeavesOutAnOrderOfAPurgedUnit proves that a change order whose unit no longer
// exists does not fail the list of the others under a limit.
func TestListLeavesOutAnOrderOfAPurgedUnit(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	kept := e.create(t, "ws-1")
	e.create(t, "ws-1", "ws-3")

	got, err := e.limited(t, "", "opentofu:acme/net-3").List(t.Context(), person("alice"), filterOf("acme"))
	if err != nil || len(got.Orders) != 1 || got.Orders[0].ID() != kept.ID() || got.LeftOut != 1 {
		t.Errorf("List = %d orders, left out %d, %v, want %s and 1", len(got.Orders), got.LeftOut, err, kept.ID())
	}
}
