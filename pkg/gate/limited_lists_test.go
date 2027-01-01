package gate_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	principalpkg "opendustpan.org/opendustpan/pkg/principal"
)

// scopeOf is an authorizer that allows everything and lists scope.
type scopeOf struct{ scope identity.Scope }

func (scopeOf) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return nil
}

func (s scopeOf) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return s.scope, nil
}

// TestLimitedListOfNamespaces proves that the scope of an action on namespaces leaves
// out a namespace that a limit forbids, for a scope of named namespaces and for a scope
// of every object, and that the scope of another action stays.
func TestLimitedListOfNamespaces(t *testing.T) {
	t.Parallel()

	const (
		read  = `forbid (principal, action == OpenDustpan::Action::"namespace:read", resource);`
		units = `forbid (principal, action == OpenDustpan::Action::"unit:read", resource);`
	)

	acme, other := identity.NamespaceObject("acme"), identity.NamespaceObject("globex")
	named := identity.Scope{Namespaces: []identity.Object{acme, other}, Collections: nil, Units: nil, Principals: nil}

	for _, tc := range []struct {
		name, limit string
		scope       identity.Scope
		action      identity.Action
		hidden      bool
	}{
		{"named, no limit", "", named, identity.ActionNamespaceRead, false},
		{"named, a limit", read, named, identity.ActionNamespaceRead, true},
		{"every object, a limit", read, identity.Every(), identity.ActionNamespaceRead, true},
		{"every object, a limit of another action", units, identity.Every(), identity.ActionNamespaceRead, false},
		{"units, a limit", units, identity.Every(), identity.ActionUnitRead, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newSWEnv(t, swUnits{collections: nil, labels: nil}, nil)
			if tc.limit != "" {
				e.putLimit(t, gate.NamespaceScope("acme"), "limit-1", tc.limit)
			}

			got, err := gate.LimitedAuthorizer(scopeOf{scope: tc.scope}, e.svc).
				ListObjects(t.Context(), principal("ci", false), tc.action)
			if err != nil {
				t.Fatal(err)
			}

			if hidden := hidesAcme(t, got); hidden != tc.hidden {
				t.Errorf("acme hidden = %t, want %t", hidden, tc.hidden)
			}

			if n := len(e.records(t)); n != 0 {
				t.Errorf("the list wrote %d decision records, want none", n)
			}
		})
	}
}

// hidesAcme reports whether scope leaves out acme. It fails the test when scope does not
// cover globex, or when its left-out namespaces do not agree.
func hidesAcme(t *testing.T, scope identity.Scope) bool {
	t.Helper()

	hidden := !scope.Contains(identity.NamespaceObject("acme"))

	if !scope.Contains(identity.NamespaceObject("globex")) {
		t.Errorf("scope = %+v, want globex in it", scope)
	}

	if excluded, every := scope.EveryObjectExcept(); every && slices.Contains(excluded, "acme") != hidden {
		t.Errorf("left-out namespaces = %v, want acme = %t", excluded, hidden)
	}

	return hidden
}

// failingNames is a list of the namespaces that does not answer.
func failingNames(context.Context) ([]namespace.Name, error) {
	return nil, errUnitsDown
}

// TestLimitedListFailsClosed proves that a list gives no scope when the server cannot
// read the namespaces or decide the limits.
func TestLimitedListFailsClosed(t *testing.T) {
	t.Parallel()

	const read = `forbid (principal, action == OpenDustpan::Action::"namespace:read", resource);`

	engineDown := newSWEnv(t, swUnits{collections: nil, labels: nil}, errEngineDown)
	engineDown.putLimit(t, gate.NamespaceScope("acme"), "limit-1", read)

	namesDown := newSWEnv(t, swUnits{collections: nil, labels: nil}, nil)
	namesDown.putLimit(t, gate.NamespaceScope("acme"), "limit-1", read)

	noNames, err := gate.NewService(gate.ServiceConfig{
		Store: namesDown.store, Engine: stubEngine{Engine: nil}, Producers: nil, Units: stubUnits{},
		Subjects: swSubjects{}, Fences: stubFences{}, Namespaces: failingNames, KindReader: fixedKind("production"),
		IsDev: principalpkg.IsDevSubject, BreakGlass: nil, Authorizer: nil, Now: nil,
		Log: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		svc  *gate.Service
		want error
	}{
		"the engine":     {engineDown.svc, errEngineDown},
		"the namespaces": {noNames, errUnitsDown},
	} {
		got, err := gate.LimitedAuthorizer(scopeOf{scope: identity.Every()}, tc.svc).
			ListObjects(t.Context(), principal("ci", false), identity.ActionNamespaceRead)
		if !errors.Is(err, tc.want) || !got.IsEmpty() {
			t.Errorf("%s: ListObjects() = %+v, %v, want no scope and %v", name, got, err, tc.want)
		}
	}
}
