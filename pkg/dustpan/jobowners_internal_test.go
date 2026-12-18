package dustpan

import (
	"context"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/objectcontext"
)

type ownerContextStore struct {
	objectcontext.Store

	rows []objectcontext.Entry
	refs []objectcontext.Ref
	err  error
}

func (s *ownerContextStore) Entries(_ context.Context, refs []objectcontext.Ref) ([]objectcontext.Entry, error) {
	s.refs = slices.Clone(refs)
	return s.rows, s.err
}

type ownerMembership struct {
	name collection.Name
	err  error
}

func (m ownerMembership) Collection(_ context.Context, _ identity.Object) (collection.Name, error) {
	return m.name, m.err
}

func ownerEntry(ref objectcontext.Ref, owners ...string) objectcontext.Entry {
	var e objectcontext.Entry
	e.Object, e.Source, e.Fields.Owners = ref, objectcontext.SourceAPI, owners
	return e
}

func ownerUnit(t *testing.T) (identity.Object, gate.Scope) {
	t.Helper()
	unit, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatal(err)
	}
	scope, err := gate.UnitScope("acme", "opentofu", "web")
	if err != nil {
		t.Fatal(err)
	}

	scope, err = scope.WithUnitID("u-web")
	if err != nil {
		t.Fatal(err)
	}

	return unit.WithUnitID("u-web"), scope
}

func TestJobOwnersScopes(t *testing.T) {
	t.Parallel()
	unit, scope := ownerUnit(t)
	ns := objectcontext.NamespaceRef("acme")
	col := objectcontext.CollectionRef("acme", "apps")
	ref := objectcontext.UnitRef(graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "u-web"})
	wide := ownerEntry(ns, "group:ops")
	middle := ownerEntry(col, "principal:p-web")
	output := ownerEntry(ref, "group:release")
	output.Source = objectcontext.SourceOutput

	for _, tc := range []struct {
		name  string
		scope gate.Scope
		refs  []objectcontext.Ref
		rows  []objectcontext.Entry
		want  job.UnitOwner
	}{
		{
			"namespace", gate.NamespaceScope("acme"),
			[]objectcontext.Ref{ns},
			[]objectcontext.Entry{wide},
			job.UnitOwner{PrincipalID: "", GroupName: "ops"},
		},
		{
			"collection", gate.CollectionScope("acme", "Apps"),
			[]objectcontext.Ref{col, ns},
			[]objectcontext.Entry{middle, wide},
			job.UnitOwner{PrincipalID: "p-web", GroupName: ""},
		},
		{
			"inherit", scope,
			[]objectcontext.Ref{ref, col, ns},
			[]objectcontext.Entry{middle, wide},
			job.UnitOwner{PrincipalID: "p-web", GroupName: ""},
		},
		{
			"output", scope,
			[]objectcontext.Ref{ref, col, ns},
			[]objectcontext.Entry{ownerEntry(ref, "group:api"), output, middle, wide},
			job.UnitOwner{PrincipalID: "", GroupName: "release"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := &ownerContextStore{Store: nil, rows: tc.rows, refs: nil, err: nil}
			reader := jobOwners{store: store, members: ownerMembership{name: "apps", err: nil}}
			got, err := reader.UnitOwners(t.Context(), unit, tc.scope)
			if err != nil || !slices.Equal(store.refs, tc.refs) || !slices.Equal(got, []job.UnitOwner{tc.want}) {
				t.Fatalf("refs = %v, owners = %v, error = %v, want %v and %v", store.refs, got, err, tc.refs, tc.want)
			}
		})
	}
}

func TestJobOwnersUncollected(t *testing.T) {
	t.Parallel()
	unit, scope := ownerUnit(t)
	ns := objectcontext.NamespaceRef("acme")
	store := &ownerContextStore{
		Store: nil,
		rows:  []objectcontext.Entry{ownerEntry(ns, "operations")},
		refs:  nil,
		err:   nil,
	}
	reader := jobOwners{store: store, members: ownerMembership{name: "", err: gate.ErrNotFound}}
	got, err := reader.UnitOwners(t.Context(), unit, scope)
	if err != nil || len(got) != 0 ||
		len(store.refs) != 2 || store.refs[1] != ns {
		t.Fatalf(
			"refs = %v, owners = %v, error = %v, want the unit and namespace and no eligible owner",
			store.refs,
			got,
			err,
		)
	}

	store.rows = nil
	got, err = reader.UnitOwners(t.Context(), unit, scope)
	if err != nil || len(got) != 0 {
		t.Fatalf("empty context = %v, %v, want no owners", got, err)
	}
}

func TestJobOwnersRefusals(t *testing.T) {
	t.Parallel()
	unit, scope := ownerUnit(t)
	other, err := scope.WithUnitID("u-other")
	if err != nil {
		t.Fatal(err)
	}
	ns := objectcontext.NamespaceRef("acme")
	good := ownerEntry(ns, "group:ops")
	badSource := good
	badSource.Source = objectcontext.SourceOutput
	store := &ownerContextStore{Store: nil, rows: []objectcontext.Entry{good}, refs: nil, err: nil}
	members := ownerMembership{name: "apps", err: nil}
	reader := jobOwners{store: store, members: members}
	var zero gate.Scope
	for _, tc := range []struct {
		name   string
		reader jobOwners
		scope  gate.Scope
	}{
		{"zero scope", reader, zero},
		{"installation", reader, gate.InstallationScope()},
		{"other namespace", reader, gate.NamespaceScope("other")},
		{"other collection", reader, gate.CollectionScope("acme", "other")},
		{"other unit", reader, other},
		{"no context store", jobOwners{store: nil, members: members}, scope},
		{"no membership reader", jobOwners{store: store, members: nil}, scope},
		{"membership error", jobOwners{store: store, members: ownerMembership{name: "", err: gate.ErrUnavailable}}, scope},
	} {
		got, readErr := tc.reader.UnitOwners(t.Context(), unit, tc.scope)
		if readErr == nil || len(got) != 0 || store.refs != nil {
			t.Fatalf("%s: got %v, %v, refs %v, want refusal before the context read", tc.name, got, readErr, store.refs)
		}
	}

	for _, tc := range []struct {
		name string
		rows []objectcontext.Entry
		err  error
	}{
		{"context error", []objectcontext.Entry{good}, gate.ErrUnavailable},
		{"malformed owner", []objectcontext.Entry{ownerEntry(ns, "group:ops", "principal:")}, nil},
		{"narrower layer", []objectcontext.Entry{ownerEntry(objectcontext.CollectionRef("acme", "apps"), "group:ops")}, nil},
		{"duplicate source", []objectcontext.Entry{good, good}, nil},
		{"output on namespace", []objectcontext.Entry{badSource}, nil},
	} {
		store.rows, store.err = tc.rows, tc.err
		got, readErr := reader.UnitOwners(t.Context(), unit, gate.NamespaceScope("acme"))
		if readErr == nil || len(got) != 0 {
			t.Fatalf("%s: got %v, %v, want refusal", tc.name, got, readErr)
		}
	}
}

// TestJobOwnersRefusesAMissingUnitID proves that a read without the stable ID
// of the unit stops before the context read.
func TestJobOwnersRefusesAMissingUnitID(t *testing.T) {
	t.Parallel()
	unit, _ := ownerUnit(t)
	store := &ownerContextStore{
		Store: nil, rows: []objectcontext.Entry{ownerEntry(objectcontext.NamespaceRef("acme"), "group:ops")},
		refs: nil, err: nil,
	}
	reader := jobOwners{store: store, members: ownerMembership{name: "apps", err: nil}}

	bareScope, err := gate.UnitScope("acme", "opentofu", "web")
	if err != nil {
		t.Fatal(err)
	}
	bareUnit, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		unit  identity.Object
		scope gate.Scope
	}{
		{"unit scope without unit ID", unit, bareScope},
		{"object without unit ID at a collection", bareUnit, gate.CollectionScope("acme", "apps")},
		{"object without unit ID at a unit", bareUnit, bareScope},
	} {
		got, readErr := reader.UnitOwners(t.Context(), tc.unit, tc.scope)
		if readErr == nil || len(got) != 0 || store.refs != nil {
			t.Fatalf("%s: got %v, %v, refs %v, want refusal before the context read", tc.name, got, readErr, store.refs)
		}
	}
}

// TestMatchesOwnerScopeNeedsAUnitID sends a unit scope without a stable ID
// straight to matchesOwnerScope. ownerRefs refuses an object without a unit
// ID too, but this check must refuse on its own.
func TestMatchesOwnerScopeNeedsAUnitID(t *testing.T) {
	t.Parallel()
	unit, scope := ownerUnit(t)
	bareScope, err := gate.UnitScope("acme", "opentofu", "web")
	if err != nil {
		t.Fatal(err)
	}
	bareUnit, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatal(err)
	}

	if !matchesOwnerScope(scope, unit) {
		t.Fatal("a unit scope with the ID of the unit does not match")
	}
	if matchesOwnerScope(bareScope, unit) || matchesOwnerScope(bareScope, bareUnit) {
		t.Fatal("a unit scope without a unit ID matches")
	}
}
