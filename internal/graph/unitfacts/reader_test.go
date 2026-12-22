package unitfacts_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/graph/unitfacts"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/objectcontext"
)

var errPrivateRow = errors.New("private row canary")

type batch struct {
	rows       map[access.UnitRef]access.UnitState
	membership map[graph.Unit]collection.Name
	calls      []string
	fail       string
	reviewed   []access.UnitRef
	units      []graph.Unit
	refs       []objectcontext.Ref
}

func (b *batch) ReviewUnits(_ context.Context, refs []access.UnitRef) (map[access.UnitRef]access.UnitState, error) {
	b.reviewed = refs
	return b.rows, b.call("review")
}

func (b *batch) GraphCollections(_ context.Context, units []graph.Unit) (map[graph.Unit]collection.Name, error) {
	b.units = units
	return b.membership, b.call("membership")
}

func (b *batch) Entries(_ context.Context, refs []objectcontext.Ref) ([]objectcontext.Entry, error) {
	b.refs = refs
	return nil, b.call("context")
}

func (b *batch) call(stage string) error {
	b.calls = append(b.calls, stage)
	if b.fail == stage {
		return errPrivateRow
	}
	return nil
}

func ref(u graph.Unit) access.UnitRef { return access.UnitRef{Namespace: u.Namespace, ID: u.ID} }

func object(t *testing.T, u graph.Unit, name string) identity.Object {
	t.Helper()
	obj, err := identity.UnitObject(u.Tool, u.Namespace, name)
	if err != nil {
		t.Fatal(err)
	}
	return obj.WithUnitID(u.ID)
}

func TestDescribe(t *testing.T) {
	t.Parallel()
	a := graph.Unit{Namespace: "acme", Tool: "pulumi", ID: "one"}
	b := graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "two"}
	missing := a
	missing.ID = "gone"
	var store batch
	store.rows = map[access.UnitRef]access.UnitState{
		ref(a): {Object: object(t, a, "project/prod"), Deleted: true},
		ref(b): {Object: object(t, b, "current"), Deleted: false},
	}
	store.membership = map[graph.Unit]collection.Name{b: "apps", missing: "private"}
	reader := unitfacts.New(&store)
	units := []graph.Unit{a, missing, b}
	stages := []string{"review", "membership", "context"}
	for i, stage := range stages {
		store.fail, store.calls = stage, nil
		got, err := reader.Describe(t.Context(), units)
		if !errors.Is(err, unitfacts.ErrRead) || err.Error() != unitfacts.ErrRead.Error() || got != nil ||
			!slices.Equal(store.calls, stages[:i+1]) {
			t.Fatalf("%s: %v, %v, %v", stage, got, err, store.calls)
		}
	}
	store.fail, store.calls = "", nil
	want := map[graph.Unit]graph.Facts{
		a: {Name: "project/prod", Deleted: true, Collection: "", Owners: nil},
		b: {Name: "current", Deleted: false, Collection: "apps", Owners: nil},
	}
	got, err := reader.Describe(t.Context(), units)
	if err != nil || !reflect.DeepEqual(got, want) || !slices.Equal(store.calls, stages) ||
		!slices.Equal(store.units, []graph.Unit{a, b}) {
		t.Fatalf("facts %v, %v, calls %v, membership %v", got, err, store.calls, store.units)
	}
	if !slices.Equal(store.reviewed, []access.UnitRef{ref(a), ref(missing), ref(b)}) {
		t.Fatalf("review refs %v", store.reviewed)
	}
	checkRefs(t, store.refs, a, b)
}

func checkRefs(t *testing.T, got []objectcontext.Ref, a, b graph.Unit) {
	t.Helper()
	refs := []objectcontext.Ref{
		objectcontext.UnitRef(a),
		objectcontext.UnitRef(b),
		objectcontext.CollectionRef(b.Namespace, "apps"),
		objectcontext.NamespaceRef(a.Namespace),
	}
	for _, r := range refs {
		if len(got) != len(refs) || !slices.Contains(got, r) {
			t.Fatalf("context refs %v", got)
		}
	}
}

func TestReviewIdentity(t *testing.T) {
	t.Parallel()
	u := graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "one"}
	for _, row := range []graph.Unit{
		{Namespace: "other", Tool: u.Tool, ID: u.ID},
		{Namespace: u.Namespace, Tool: u.Tool, ID: "other"},
		{Namespace: u.Namespace, Tool: "pulumi", ID: u.ID},
	} {
		var store batch
		store.rows = map[access.UnitRef]access.UnitState{ref(u): {Object: object(t, row, "private"), Deleted: false}}
		got, err := unitfacts.New(&store).Describe(t.Context(), []graph.Unit{u})
		if err != nil || len(got) != 0 || !slices.Equal(store.calls, []string{"review"}) {
			t.Fatalf("%v: %v, %v, %v", row, got, err, store.calls)
		}
	}
}

func TestMalformed(t *testing.T) {
	t.Parallel()
	var store batch
	reader := unitfacts.New(&store)
	for _, tc := range []struct{ tool, name, col string }{
		{"pulumi", "private", "apps"},
		{"opentofu", "invalid.name", "apps"},
		{"opentofu", "valid", "ab"},
		{"unknowntool", "valid", "apps"},
	} {
		u := graph.Unit{Namespace: "acme", Tool: tc.tool, ID: "one"}
		store.rows = map[access.UnitRef]access.UnitState{ref(u): {Object: object(t, u, tc.name), Deleted: false}}
		store.membership = map[graph.Unit]collection.Name{u: collection.Name(tc.col)}
		got, err := reader.Describe(t.Context(), []graph.Unit{u})
		if got != nil || !errors.Is(err, unitfacts.ErrRead) || store.refs != nil {
			t.Fatalf("%v: %v, %v", tc, got, err)
		}
	}
	store.calls = nil
	invalid := []graph.Unit{{Namespace: "acme", Tool: "pulumi", ID: "bad/name"}}
	if _, err := reader.Describe(t.Context(), invalid); !errors.Is(err, graph.ErrInvalidUnit) {
		t.Fatal(err)
	}
	large := make([]graph.Unit, graph.MaxBatch+1)
	for i := range large {
		large[i] = graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "one"}
	}
	if _, err := reader.Describe(t.Context(), large); !errors.Is(err, graph.ErrInvalidQuery) {
		t.Fatal(err)
	}
	if len(store.calls) != 0 {
		t.Fatal(store.calls)
	}
}

func TestNilStore(t *testing.T) {
	t.Parallel()
	u := graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "one"}
	got, err := unitfacts.New(nil).Describe(t.Context(), []graph.Unit{u})
	if got != nil || !errors.Is(err, unitfacts.ErrRead) {
		t.Fatalf("nil store: %v, %v", got, err)
	}
}
