package graphaccess_test

import (
	"context"
	"log/slog"
	"testing"

	"opendustpan.org/opendustpan/internal/graph/graphtest"
	"opendustpan.org/opendustpan/internal/graphaccess"
	"opendustpan.org/opendustpan/internal/limittest"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// limitStore is a gate store that holds a limit and cannot read it.
type limitStore struct{ gate.Store }

func (limitStore) HasAccessLimits(context.Context) (bool, error) { return true, nil }

func (limitStore) Snapshot(context.Context, []gate.Scope) (gate.Config, error) {
	var none gate.Config

	return none, errPrivate
}

type limitEngine struct{ gate.Engine }

// limitFacts gives the facts of a unit and of a caller.
type limitFacts struct{}

func (limitFacts) Unit(_ context.Context, obj identity.Object) (gate.UnitInfo, error) {
	return gate.UnitInfo{Current: obj, Collection: "", Labels: nil}, nil
}

func (limitFacts) Subject(context.Context, identity.Principal) (gate.Subject, error) {
	var none gate.Subject

	return none, nil
}

func (limitFacts) Fence(_ context.Context, ns namespace.Name) (namespace.Fence, error) {
	return namespace.Fence{Namespace: ns, FailoverVersion: 1}, nil
}

func (limitFacts) ReadKind(context.Context) (string, error) { return "production", nil }

// limited returns f as the authorizer of a server whose store answers the limits.
func (f *fixture) limited(t *testing.T, store gate.Store) graphaccess.Ports {
	t.Helper()

	svc, err := gate.NewService(gate.ServiceConfig{
		Store: store, Engine: limitEngine{Engine: nil}, Producers: nil, Units: limitFacts{},
		Subjects: limitFacts{}, Fences: limitFacts{},
		Namespaces: func(context.Context) ([]namespace.Name, error) { return nil, nil },
		KindReader: limitFacts{}, IsDev: principal.IsDevSubject, BreakGlass: nil, Authorizer: nil, Now: testNow,
		Log: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("gate service: %v", err)
	}

	ports := f.ports()
	ports.Authorizer = gate.LimitedAuthorizer(f, svc)

	return ports
}

// TestLimitsFailClosed proves that a unit that the grants give is not shown when the
// server cannot ask the access limits for it: with limits that it cannot read, with a
// store that does not answer, with no store, and for a unit with another identity.
func TestLimitsFailClosed(t *testing.T) {
	t.Parallel()

	u := graphtest.Unit("team", "member")

	for name, tc := range map[string]struct {
		stored graph.Unit
		change func(f *fixture, ports *graphaccess.Ports)
		// reason is empty when the read answers without the unit.
		reason string
	}{
		"limits":   {u, func(*fixture, *graphaccess.Ports) {}, graphaccess.ReasonLimits},
		"review":   {u, func(f *fixture, _ *graphaccess.Ports) { f.fail = "review" }, graphaccess.ReasonReview},
		"no store": {u, func(_ *fixture, p *graphaccess.Ports) { p.Store = nil }, graphaccess.ReasonNoReadPorts},
		"identity": {graphtest.Unit("team", "replaced"), func(*fixture, *graphaccess.Ports) {}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := setup(t)
			f.scope = identity.Every()
			f.states[ref(u)] = access.UnitState{Object: object(t, tc.stored), Deleted: false}
			ports := f.limited(t, limitStore{Store: nil})
			tc.change(f, &ports)

			got, err := graphaccess.New(ports, f.caller).Readable(t.Context(), []graph.Unit{u})
			if len(got) != 0 || (err == nil) != (tc.reason == "") {
				t.Fatalf("readable = %v, %v, want no unit, and an error only with a reason", got, err)
			}

			if tc.reason != "" {
				f.wantDenial(t, tc.reason)
			}
		})
	}
}

// TestLimitsHideOnlyTheRefusedUnit checks a list with two grants under one limit.
func TestLimitsHideOnlyTheRefusedUnit(t *testing.T) {
	t.Parallel()

	f := setup(t)
	f.scope = identity.Every()
	hidden, visible := graphtest.Unit("team", "hidden"), graphtest.Unit("team", "visible")
	units := []graph.Unit{hidden, visible}
	for _, u := range units {
		f.states[ref(u)] = access.UnitState{Object: object(t, u), Deleted: false}
	}

	ports := f.ports()
	ports.Authorizer = limittest.New(t, f, limittest.Limit{
		InHidden: func(obj identity.Object) bool { return obj.UnitID() == hidden.ID },
		Policy:   limittest.HideCollection("unit:read"),
		Broken:   "", Purged: "", Actions: []string{"unit:read"},
	}).Authorizer

	got, err := graphaccess.New(ports, f.caller).Readable(t.Context(), units)
	if err != nil || len(got) != 1 || !got[visible] || len(f.entries) != 0 {
		t.Fatalf("readable = %v, %v, entries = %d, want only the visible unit and no denial", got, err, len(f.entries))
	}
}
