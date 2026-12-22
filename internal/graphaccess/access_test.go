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
	"opendustpan.org/opendustpan/pkg/audit"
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
	entries                     []audit.Entry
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

func (f *fixture) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	if err := f.failure("audit"); err != nil {
		return audit.Entry{}, err
	}

	f.entries = append(f.entries, e)

	return e, nil
}

var errPrivate = errors.New("private-canary")

func testNow() time.Time { return time.UnixMilli(1800000000000).UTC() }

func (f *fixture) ports() graphaccess.Ports {
	return graphaccess.Ports{Authorizer: f, Collections: f, Store: f, Audit: f, Now: testNow}
}

func (f *fixture) sources() graph.Sources {
	return graph.Sources{Access: graphaccess.New(f.ports(), f.caller), Units: f, Edges: nil, Now: testNow}
}

// wantDenial checks that the audit log holds exactly one denied entry of the
// caller with reason, and that no entry holds a name, an ID or an error text
// of a lookup.
func (f *fixture) wantDenial(t *testing.T, reason string) {
	t.Helper()

	if len(f.entries) != 1 {
		t.Fatalf("audit entries = %+v, want one denied entry", f.entries)
	}

	e := f.entries[0]
	got := [...]any{e.Namespace, e.Subject, e.Action, e.Object, e.Kind, e.Outcome, e.Reason, e.At}
	want := [...]any{
		audit.ServerScope, f.caller.Subject, string(identity.ActionUnitRead), graphaccess.AuditObject,
		audit.KindSecurity, audit.OutcomeDenied, reason, testNow(),
	}

	if got != want {
		t.Fatalf("audit entry = %v, want %v", got, want)
	}

	if text := e.Reason + e.Object; strings.Contains(text, "private-canary") || strings.Contains(text, "member") {
		t.Fatalf("audit entry %+v holds a lookup detail", e)
	}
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

	for stage, row := range map[string]struct {
		calls  [3]int
		reason string
	}{
		"list":    {[3]int{1, 0, 0}, graphaccess.ReasonScope},
		"members": {[3]int{2, 1, 0}, graphaccess.ReasonMembers},
		"review":  {[3]int{2, 1, 1}, graphaccess.ReasonReview},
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
			if gotCalls := [3]int{f.lists, f.collections, f.reviews}; gotCalls != row.calls {
				t.Fatalf("list, membership and review calls = %v, want %v", gotCalls, row.calls)
			}
			if err == nil || err.Error() != "check access: cannot determine graph read access" ||
				!reflect.DeepEqual(got, emptyWalk) {
				t.Fatalf("lookup failure = %+v, %v", got, err)
			}
			f.wantDenial(t, row.reason)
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

// TestRefusalThatCannotBeRecorded checks that the read fails closed when the
// audit log cannot record the refusal, and that the error says so.
func TestRefusalThatCannotBeRecorded(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(f *fixture) graph.Access{
		"audit store fails": func(f *fixture) graph.Access {
			f.fail = "audit"

			p := f.ports()
			p.Authorizer = failingAuthorizer{Authorizer: nil}

			return graphaccess.New(p, f.caller)
		},
		"no audit store": func(f *fixture) graph.Access {
			p := f.ports()
			p.Authorizer, p.Audit = failingAuthorizer{Authorizer: nil}, nil

			return graphaccess.New(p, f.caller)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := setup(t)
			got, err := change(f).Readable(t.Context(), []graph.Unit{graphtest.Unit("team", "member")})
			if err == nil || got != nil || !strings.Contains(err.Error(), "cannot record the refusal") ||
				strings.Contains(err.Error(), "private-canary") {
				t.Fatalf("unrecorded refusal = %v, %v", got, err)
			}
		})
	}
}

// failingAuthorizer is an authorizer whose scope read always fails.
type failingAuthorizer struct{ identity.Authorizer }

func (failingAuthorizer) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{}, errPrivate
}

// TestNoAccessPortFailsClosed checks the reader without an authorizer, and
// without the collection ports when a collection grant must be read.
func TestNoAccessPortFailsClosed(t *testing.T) {
	t.Parallel()

	u := graphtest.Unit("team", "member")
	for name, build := range map[string]func(f *fixture) graph.Access{
		"no authorizer": func(f *fixture) graph.Access {
			p := f.ports()
			p.Authorizer = nil

			return graphaccess.New(p, f.caller)
		},
		"no collection port": func(f *fixture) graph.Access {
			p := f.ports()
			p.Collections = nil

			return graphaccess.New(p, f.caller)
		},
		"no review store": func(f *fixture) graph.Access {
			p := f.ports()
			p.Store = nil

			return graphaccess.New(p, f.caller)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := setup(t)
			f.ids = []string{u.ID}
			got, err := build(f).Readable(t.Context(), []graph.Unit{u})
			if err == nil || err.Error() != "cannot determine graph read access" || got != nil {
				t.Fatalf("missing port = %v, %v, want the fixed text of a refusal and no result", got, err)
			}
			f.wantDenial(t, graphaccess.ReasonNoReadPorts)
		})
	}
}

// TestHostileScope sends scopes that name the requested unit in a way that
// must not give it. Each row must leave the unit hidden, read no membership
// of another namespace, and write no audit entry: a hidden unit is not an
// error.
func TestHostileScope(t *testing.T) {
	t.Parallel()

	u := graphtest.Unit("team", "member")
	for name, row := range map[string]struct {
		arrange     func(t *testing.T, f *fixture)
		collections int
	}{
		"a unit grant of another namespace with the same tool and ID": {func(t *testing.T, f *fixture) {
			t.Helper()
			f.scope = scopeOf(nil, []identity.Object{object(t, graphtest.Unit("other", u.ID))}, nil)
		}, 0},
		"a unit grant with the same namespace and ID and another tool": {func(t *testing.T, f *fixture) {
			t.Helper()
			f.scope = scopeOf(nil, []identity.Object{
				object(t, graph.Unit{Namespace: u.Namespace, Tool: "opentofu", ID: u.ID}),
			}, nil)
		}, 0},
		"a unit grant in a namespace that the scope leaves out": {func(t *testing.T, f *fixture) {
			t.Helper()
			f.scope = identity.Every(u.Namespace)
			f.scope.Units = []identity.Object{object(t, u)}
		}, 0},
		"a namespace grant of another namespace": {func(_ *testing.T, f *fixture) {
			f.scope = scopeOf([]identity.Object{identity.NamespaceObject("other")}, nil, nil)
		}, 0},
		"a collection of another namespace that lists the ID": {func(_ *testing.T, f *fixture) {
			f.col = identity.CollectionObject("other", "blue").WithCollectionID("col-other")
			f.scope = scopeOf(nil, nil, []identity.Object{f.col})
			f.ids = []string{u.ID}
		}, 0},
		"a collection that the scope leaves out": {func(_ *testing.T, f *fixture) {
			f.scope = identity.Every(u.Namespace)
			f.scope.Collections = []identity.Object{f.col}
			f.ids = []string{u.ID}
		}, 0},
		"a member whose stored unit is in another namespace": {func(t *testing.T, f *fixture) {
			t.Helper()
			f.ids = []string{u.ID}
			f.states[ref(u)] = access.UnitState{Object: object(t, graphtest.Unit("other", u.ID)), Deleted: false}
		}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := setup(t)
			row.arrange(t, f)
			got, err := f.sources().Access.Readable(t.Context(), []graph.Unit{u})
			if err != nil || len(got) != 0 || got[u] {
				t.Fatalf("hostile scope = %v, %v, want no readable unit", got, err)
			}
			if f.collections != row.collections || len(f.entries) != 0 {
				t.Fatalf("membership reads %d, want %d; audit entries %+v, want none",
					f.collections, row.collections, f.entries)
			}
		})
	}
}

// scopeOf returns a scope with only the explicit grants on namespaces, units
// and collections.
func scopeOf(namespaces, units, collections []identity.Object) identity.Scope {
	var s identity.Scope
	s.Namespaces, s.Units, s.Collections = namespaces, units, collections

	return s
}
