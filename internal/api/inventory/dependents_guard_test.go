package inventory_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/inventory"
	"opendustpan.org/opendustpan/pkg/graph"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// anyIDReader answers each GetUnit with row, whatever the ID, so that only
// the guard under test can refuse the request.
type anyIDReader struct {
	coreinventory.Reader

	row   coreinventory.Entry
	gets  *atomic.Int64
	reuse bool
}

func (a anyIDReader) GetUnit(_ context.Context, id string) (coreinventory.Entry, error) {
	a.gets.Add(1)
	row := a.row
	if a.reuse {
		row.UnitID = id
	}

	return row, nil
}

// acmeEntry returns the first unit row of the acme fixture.
func acmeEntry(t *testing.T) coreinventory.Entry {
	t.Helper()

	rows := unitEntries()["acme"]
	if len(rows) == 0 {
		t.Fatal("the acme fixture has no unit row")
	}

	return rows[0]
}

func dependentsRequest(ns, id string) *http.Request {
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	r.SetPathValue("namespace", ns)
	r.SetPathValue("unit_id", id)

	return r
}

// TestResolveDependentsRefusesHostilePath sends each hostile path value to
// the resolver alone. The resolver must refuse it before it reads the store.
func TestResolveDependentsRefusesHostilePath(t *testing.T) {
	t.Parallel()

	row := acmeEntry(t)
	for _, tc := range []struct{ name, ns, id string }{
		{"unit ID with a space", "acme", "stk acme"},
		{"unit ID too long", "acme", strings.Repeat("a", 101)},
		{"namespace not valid", "Not A Namespace", acmeUnitID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var gets atomic.Int64
			reader := anyIDReader{Reader: nil, row: row, gets: &gets, reuse: true}
			_, err := inventory.ResolveDependentsForTest(reader, dependentsRequest(tc.ns, tc.id))
			if !errors.Is(err, coreinventory.ErrUnitNotFound) {
				t.Fatalf("resolve = %v, want ErrUnitNotFound", err)
			}

			if n := gets.Load(); n != 0 {
				t.Fatalf("GetUnit calls = %d, want none for a hostile path", n)
			}
		})
	}
}

// TestResolveDependentsRefusesHostileRow sends each hostile stored row to the
// resolver alone.
func TestResolveDependentsRefusesHostileRow(t *testing.T) {
	t.Parallel()

	row := acmeEntry(t)
	otherID, damagedNamespace, badTool, badName := row, row, row, row
	otherID.UnitID = "stk-other"
	damagedNamespace.Namespace = namespace.Name("Not A Namespace")
	badTool.Tool = "bad tool"
	badName.Name = "web:prod"

	for _, tc := range []struct {
		name string
		ns   string
		row  coreinventory.Entry
	}{
		{"row in another real namespace", "globex", row},
		{"row with another unit ID", "acme", otherID},
		{"row with a namespace that is not valid", "-", damagedNamespace},
		{"row with a tool that is not valid", "acme", badTool},
		{"row with a name that is not valid", "acme", badName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var gets atomic.Int64
			reader := anyIDReader{Reader: nil, row: tc.row, gets: &gets, reuse: false}
			_, err := inventory.ResolveDependentsForTest(reader, dependentsRequest(tc.ns, row.UnitID))
			if !errors.Is(err, coreinventory.ErrUnitNotFound) {
				t.Fatalf("resolve = %v, want ErrUnitNotFound", err)
			}
		})
	}

	var gets atomic.Int64
	reader := anyIDReader{Reader: nil, row: row, gets: &gets, reuse: false}
	for _, ns := range []string{"acme", "-"} {
		obj, err := inventory.ResolveDependentsForTest(reader, dependentsRequest(ns, row.UnitID))
		if err != nil || obj.UnitID() != row.UnitID || obj.Namespace() != row.Namespace {
			t.Fatalf("resolve %s = %v, %v, want the stored unit", ns, obj, err)
		}
	}
}

type fixedEdges []graph.Edge

func (f fixedEdges) Edges(context.Context, []graph.Unit, graph.Direction, time.Time, int) ([]graph.Edge, error) {
	return f, nil
}

// TestDeclaredEdgesRefusesHostileDependent sends each hostile stored
// declaration to the declaration check alone.
func TestDeclaredEdgesRefusesHostileDependent(t *testing.T) {
	t.Parallel()

	start := graph.Unit{Namespace: "acme", Tool: "pulumi", ID: "stk-source"}
	valid := graph.Edge{
		Source: start, Dependent: graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "ws-follower"},
		Kind: "follows", Evidence: "declared", LastSeen: time.Date(2026, time.August, 3, 12, 0, 0, 0, time.UTC),
		Ambiguous: false,
	}
	self, badTool, badID := valid, valid, valid
	self.Dependent = start
	badTool.Dependent.Tool = "unknown-tool"
	badID.Dependent.ID = "ws follower"

	for _, tc := range []struct {
		name string
		edge graph.Edge
	}{
		{"the source follows itself", self},
		{"dependent with an unknown tool", badTool},
		{"dependent with an ID that is not valid", badID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			edges, err := inventory.DeclaredEdgesForTest(t.Context(), fixedEdges{tc.edge}, start)
			if err == nil || edges != nil {
				t.Fatalf("edges = %v, %v, want a refusal", edges, err)
			}
		})
	}

	if edges, err := inventory.DeclaredEdgesForTest(t.Context(), fixedEdges{valid}, start); err != nil ||
		len(edges) != 1 {
		t.Fatalf("valid edge = %v, %v", edges, err)
	}
}

// TestDeclaredDependentsRefusesUnnamedFollower checks that the projection
// refuses an edge to a follower that the walk did not describe.
func TestDeclaredDependentsRefusesUnnamedFollower(t *testing.T) {
	t.Parallel()

	source := graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "ws-source"}
	var walk graph.WalkResult
	walk.Start.Unit = source
	walk.Edges = []graph.Edge{{
		Source: source, Dependent: graph.Unit{Namespace: "acme", Tool: "pulumi", ID: "stk-hidden"},
		Kind: "follows", Evidence: "declared", LastSeen: time.Date(2026, time.August, 3, 12, 0, 0, 0, time.UTC),
		Ambiguous: false,
	}}

	doc, err := inventory.ProjectDeclarations(&walk, nil)
	if err == nil {
		t.Fatalf("projection = %+v, want a refusal", doc)
	}
}

var errStoreUnavailable = errors.New("store unavailable")

// failingReader fails each GetUnit with err.
type failingReader struct {
	coreinventory.Reader

	err error
}

func (f failingReader) GetUnit(context.Context, string) (coreinventory.Entry, error) {
	return coreinventory.Entry{}, f.err
}

// TestResolveDependentsStoreFailure checks that a store failure stays an
// error of the server and does not become a missing unit.
func TestResolveDependentsStoreFailure(t *testing.T) {
	t.Parallel()

	row := acmeEntry(t)
	for _, tc := range []struct {
		name     string
		err      error
		notFound bool
	}{
		{"store failure", errStoreUnavailable, false},
		{"missing unit", fmt.Errorf("lookup: %w", coreinventory.ErrUnitNotFound), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			reader := failingReader{Reader: nil, err: tc.err}
			_, err := inventory.ResolveDependentsForTest(reader, dependentsRequest("acme", row.UnitID))
			if err == nil || errors.Is(err, coreinventory.ErrUnitNotFound) != tc.notFound {
				t.Fatalf("resolve = %v, want not found = %t", err, tc.notFound)
			}
		})
	}
}

type failingGraph struct{}

func (failingGraph) Edges(context.Context, []graph.Unit, graph.Direction, time.Time, int) ([]graph.Edge, error) {
	return nil, errStoreUnavailable
}

func (failingGraph) Describe(context.Context, []graph.Unit) (map[graph.Unit]graph.Facts, error) {
	return nil, errStoreUnavailable
}

// TestDependentsReadFailure checks that a failed read of edges or facts stops
// the walk with an error and returns no data.
func TestDependentsReadFailure(t *testing.T) {
	t.Parallel()

	start := graph.Unit{Namespace: "acme", Tool: "pulumi", ID: "stk-source"}

	edges, err := inventory.DeclaredEdgesForTest(t.Context(), failingGraph{}, start)
	if err == nil || edges != nil {
		t.Fatalf("edges = %v, %v, want no edges and an error", edges, err)
	}

	facts, err := inventory.AuthorizedFactsForTest(t.Context(), failingGraph{}, start, "web")
	if err == nil || facts != nil {
		t.Fatalf("facts = %v, %v, want no facts and an error", facts, err)
	}
}
