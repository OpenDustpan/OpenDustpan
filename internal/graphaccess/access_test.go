package graphaccess_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/graph/graphtest"
	"opendustpan.org/opendustpan/internal/graphaccess"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
)

type fixture struct {
	identity.Authorizer
	access.ReviewStore

	t                           *testing.T
	scope                       identity.Scope
	caller                      identity.Principal
	col                         identity.Object
	ids                         []string
	states                      map[access.UnitRef]access.UnitState
	facts                       map[graph.Unit]graph.Facts
	refs                        []access.UnitRef
	fail                        string
	lists, collections, reviews int
}

func setup(t *testing.T) *fixture {
	t.Helper()

	var f fixture
	f.t = t
	f.caller.Subject = "alice"
	f.col = identity.CollectionObject("team", "blue").WithCollectionID("col-blue")
	f.scope.Collections = []identity.Object{f.col}
	f.states = make(map[access.UnitRef]access.UnitState)
	f.facts = make(map[graph.Unit]graph.Facts)

	return &f
}

func (f *fixture) ListObjects(_ context.Context, p identity.Principal, action identity.Action) (identity.Scope, error) {
	f.t.Helper()

	if !reflect.DeepEqual(p, f.caller) || action != identity.ActionUnitRead {
		f.t.Fatal("wrong caller or action")
	}

	f.lists++

	return f.scope, f.failure("list")
}

func (f *fixture) CollectionUnitIDs(_ context.Context, col identity.Object) ([]string, error) {
	f.t.Helper()

	if col != f.col {
		f.t.Fatal("unexpected collection")
	}

	f.collections++

	return f.ids, f.failure("members")
}

func (f *fixture) ReviewUnits(_ context.Context, refs []access.UnitRef) (map[access.UnitRef]access.UnitState, error) {
	f.reviews++
	f.refs = append(f.refs, refs...)

	return f.states, f.failure("review")
}

func (f *fixture) Describe(_ context.Context, units []graph.Unit) (map[graph.Unit]graph.Facts, error) {
	f.t.Helper()

	out := make(map[graph.Unit]graph.Facts)
	for _, u := range units {
		facts, ok := f.facts[u]
		if !ok {
			f.t.Fatal("read hidden facts")
		}

		out[u] = facts
	}

	return out, nil
}

var errPrivate = errors.New("private-canary")

func (f *fixture) sources() graph.Sources {
	return graph.Sources{Access: graphaccess.New(f, f, f, f.caller), Units: f, Edges: nil, Now: func() time.Time {
		return time.UnixMilli(1800000000000).UTC()
	}}
}

func (f *fixture) failure(stage string) error {
	if f.fail == stage {
		return errPrivate
	}

	return nil
}

func object(t *testing.T, u graph.Unit) identity.Object {
	t.Helper()

	obj, err := identity.UnitObject(u.Tool, u.Namespace, "project/renamed")
	if err != nil {
		t.Fatal(err)
	}

	return obj.WithUnitID(u.ID)
}

func ref(u graph.Unit) access.UnitRef {
	return access.UnitRef{Namespace: u.Namespace, ID: u.ID}
}

func TestDependents(t *testing.T) {
	t.Parallel()

	f := setup(t)
	start := graphtest.Unit("source", "start")
	direct := graphtest.Unit("team", "direct")
	first := graphtest.Unit("team", "first")
	second := graphtest.Unit("team", "second")
	f.scope.Namespaces = []identity.Object{identity.NamespaceObject(start.Namespace)}
	f.scope.Units = []identity.Object{object(t, direct)}
	f.ids = []string{first.ID, second.ID, first.ID, "unrequested"}

	for _, u := range []graph.Unit{first, second} {
		f.states[ref(u)] = access.UnitState{Object: object(t, u), Deleted: u == second}
	}

	var edges graphtest.MemoryEdges
	var nodes []graph.Node
	for _, u := range []graph.Unit{start, direct, first, second} {
		f.facts[u] = graph.Facts{
			Name:       "name-" + u.ID,
			Owners:     []string{"owner"},
			Collection: "blue",
			Deleted:    u == second,
		}
		if u != start {
			edges = append(edges, graphtest.Edge(start, u, 0))
			nodes = append(nodes, graph.Node{Unit: u, Facts: f.facts[u], Hops: 1})
		}
	}

	s := f.sources()
	want := graph.WalkResult{
		Start:    graph.Node{Unit: start, Facts: f.facts[start], Hops: 0},
		Edges:    edges,
		Nodes:    nodes,
		Complete: graph.Completeness{Since: s.Now().Add(-graph.DefaultWindow), Hidden: 5, Truncated: false},
	}
	hidden := graphtest.Unit("team", "private-canary")
	f.states[ref(hidden)] = access.UnitState{Object: object(t, hidden), Deleted: false}
	for _, u := range []graph.Unit{
		hidden, graphtest.Unit("other", direct.ID), graphtest.Unit("other", first.ID),
		{Namespace: "team", Tool: "opentofu", ID: direct.ID},
		{Namespace: "team", Tool: "opentofu", ID: first.ID},
	} {
		e := graphtest.Edge(start, u, 0)
		e.Evidence = "private-canary"
		edges = append(edges, e)
	}

	s.Edges = edges

	got, err := graph.Dependents(t.Context(), s, start)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("dependents = %+v, %v, want %+v", got, err, want)
	}

	if f.lists != 2 || f.collections != 1 || f.reviews != 1 ||
		!reflect.DeepEqual(f.refs, []access.UnitRef{ref(first), ref(second)}) {
		t.Fatalf("lists %d, collections %d, reviews %d, refs %v", f.lists, f.collections, f.reviews, f.refs)
	}
}

func TestExcludedStart(t *testing.T) {
	t.Parallel()

	f := setup(t)
	start := graphtest.Unit("team", "start")
	f.scope = identity.Every("team")
	f.scope.Units = []identity.Object{object(t, start)}
	f.scope.Collections = []identity.Object{f.col}
	s := f.sources()
	var emptyWalk graph.WalkResult
	got, err := graph.Dependents(t.Context(), s, start)
	if !errors.Is(err, graph.ErrNotFound) || !reflect.DeepEqual(got, emptyWalk) || f.collections != 0 ||
		f.lists != 1 {
		t.Fatalf("excluded start = %+v, %v, collections %d, lists %d", got, err, f.collections, f.lists)
	}
}

func TestLookupFailure(t *testing.T) {
	t.Parallel()

	for stage, calls := range map[string][3]int{
		"list":    {1, 0, 0},
		"members": {2, 1, 0},
		"review":  {2, 1, 1},
	} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()

			f := setup(t)
			start := graphtest.Unit("source", "start")
			member := graphtest.Unit("team", "member")
			f.scope.Namespaces = []identity.Object{identity.NamespaceObject(start.Namespace)}
			var facts graph.Facts
			f.facts[start] = facts
			f.ids = []string{member.ID}
			f.states[ref(member)] = access.UnitState{Object: object(t, member), Deleted: false}
			f.fail = stage
			s := f.sources()
			s.Edges = graphtest.MemoryEdges{graphtest.Edge(start, member, 0)}
			var emptyWalk graph.WalkResult
			got, err := graph.Dependents(t.Context(), s, start)
			if gotCalls := [3]int{f.lists, f.collections, f.reviews}; gotCalls != calls {
				t.Fatalf("list, membership and review calls = %v, want %v", gotCalls, calls)
			}
			if err == nil || err.Error() != "check access: cannot determine graph read access" ||
				!reflect.DeepEqual(got, emptyWalk) {
				t.Fatalf("lookup failure = %+v, %v", got, err)
			}
		})
	}
}

func TestMemberIdentity(t *testing.T) {
	t.Parallel()

	u := graphtest.Unit("team", "member")
	for name, row := range map[string]graph.Unit{
		"namespace": graphtest.Unit("other", u.ID),
		"id":        graphtest.Unit("team", "replaced"),
		"tool":      {Namespace: u.Namespace, Tool: "opentofu", ID: u.ID},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := setup(t)
			f.ids = []string{u.ID}
			f.states[ref(u)] = access.UnitState{Object: object(t, row), Deleted: false}
			got, err := f.sources().Access.Readable(t.Context(), []graph.Unit{u})
			if err != nil || len(got) != 0 || f.reviews != 1 {
				t.Fatalf("mismatched member = %v, %v, reviews %d", got, err, f.reviews)
			}
		})
	}
}

func TestCurrentScope(t *testing.T) {
	t.Parallel()

	f := setup(t)
	u := graphtest.Unit("team", "member")
	batch := []graph.Unit{u}
	reader := f.sources().Access
	f.scope = identity.Every("other")
	got, err := reader.Readable(t.Context(), batch)
	if err != nil || !got[u] {
		t.Fatalf("included namespace = %v, %v", got, err)
	}

	var scope identity.Scope
	scope.Units = []identity.Object{object(t, u).WithUnitID("old"), object(t, u).WithUnitID("")}
	scope.Collections = []identity.Object{
		f.col.WithCollectionID(""),
		identity.CollectionObject("other", "blue").WithCollectionID("col-other"),
	}
	f.scope = scope
	got, err = reader.Readable(t.Context(), batch)
	if err != nil || len(got) != 0 || f.lists != 2 || f.collections != 0 {
		t.Fatalf("revoked scope = %v, %v, lists %d, collections %d", got, err, f.lists, f.collections)
	}
}

func TestInvalidBatch(t *testing.T) {
	t.Parallel()

	f := setup(t)
	reader := f.sources().Access
	batch := make([]graph.Unit, graph.MaxBatch+1)
	for i := range batch {
		batch[i] = graphtest.Unit("team", "member")
	}

	got, err := reader.Readable(t.Context(), batch)
	if !errors.Is(err, graph.ErrInvalidQuery) || got != nil || f.lists != 0 {
		t.Fatalf("large batch = %v, %v, lists %d", got, err, f.lists)
	}

	batch[1].ID = "private-canary/"
	got, err = reader.Readable(t.Context(), batch[:2])
	if !errors.Is(err, graph.ErrInvalidUnit) || strings.Contains(err.Error(), "private-canary") || got != nil ||
		f.lists != 0 {
		t.Fatalf("invalid batch = %v, %v, lists %d", got, err, f.lists)
	}
}
