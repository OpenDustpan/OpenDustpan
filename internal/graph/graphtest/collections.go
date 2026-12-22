package graphtest

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// CollectionStore supplies the lookup and the writes for the fixture.
type CollectionStore interface {
	GraphCollections(ctx context.Context, units []graph.Unit) (map[graph.Unit]collection.Name, error)
	GetWorkspace(ctx context.Context, ref workspace.Ref) (workspace.Workspace, error)
	CreateWorkspace(ctx context.Context, w workspace.Workspace, fence namespace.Fence) error
	DeleteWorkspace(ctx context.Context, ref workspace.Ref, fence namespace.Fence, deletion inventory.Deletion) error
	CreateCollection(ctx context.Context, c collection.Collection, fence namespace.Fence, entry audit.Entry) error
	SetUnitCollection(ctx context.Context, move collection.Move, fence namespace.Fence, entry audit.Entry) error
}

// RunCollections starts with workspace web in payments.
func RunCollections(t *testing.T, s CollectionStore, ns namespace.Namespace, entry audit.Entry) {
	t.Helper()
	ctx := t.Context()
	w, err := s.GetWorkspace(ctx, workspace.Ref{Namespace: ns.Name, Name: "web"})
	if err != nil {
		t.Fatal(err)
	}
	old := graph.Unit{Namespace: ns.Name, Tool: "opentofu", ID: string(w.ID)}
	checkBatch(t, s, old)
	want := map[graph.Unit]collection.Name{old: "payments"}
	checkCollections(t, s, []graph.Unit{old}, want)

	d := inventory.Deletion{Entry: entry, PurgeAfter: entry.At.Add(time.Hour)}
	if err := s.DeleteWorkspace(ctx, w.Ref, ns.Fence(), d); err != nil {
		t.Fatal(err)
	}
	w.ID = workspace.ID(ident.NewID("ws-"))
	w.InCollection = false
	if err := s.CreateWorkspace(ctx, w, ns.Fence()); err != nil {
		t.Fatal(err)
	}
	live := graph.Unit{Namespace: ns.Name, Tool: old.Tool, ID: string(w.ID)}
	batch := []graph.Unit{old, live}
	checkCollections(t, s, batch, want)
	move := collection.Move{
		Unit: collection.UnitRef{Namespace: ns.Name, Tool: old.Tool, Name: "web"},
		To:   collection.Ref{Namespace: ns.Name, Name: "Billing"},
		From: "", ToID: "", EndsLock: false,
	}
	moveWorkspace(t, s, ns, entry, move)
	want[live] = "Billing"
	checkCollections(t, s, batch, want)
	move.From, move.To.Name = "Billing", "Operations"
	moveWorkspace(t, s, ns, entry, move)
	want[live] = "Operations"
	checkCollections(t, s, batch, want)
}

func moveWorkspace(t *testing.T, s CollectionStore, ns namespace.Namespace, entry audit.Entry, move collection.Move) {
	t.Helper()
	c := collection.Collection{CreatedAt: entry.At, ID: ident.NewID("col-"), Ref: move.To}
	entry.Action = "collection:create"
	if err := s.CreateCollection(t.Context(), c, ns.Fence(), entry); err != nil {
		t.Fatal(err)
	}
	entry.Action = "unit:move"
	move.ToID = c.ID
	if err := s.SetUnitCollection(t.Context(), move, ns.Fence(), entry); err != nil {
		t.Fatal(err)
	}
}

func checkCollections(t *testing.T, s CollectionStore, units []graph.Unit, want map[graph.Unit]collection.Name) {
	t.Helper()
	batch := make([]graph.Unit, 0, 2*len(units))
	for _, u := range units {
		wrong := u
		wrong.Tool = "pulumi"
		other := u
		other.Namespace = "other"
		batch = append(batch, wrong, other)
	}
	if rejected, err := s.GraphCollections(t.Context(), batch); err != nil || len(rejected) != 0 {
		t.Fatalf("wrong tool or namespace = %v, %v", rejected, err)
	}
	got, err := s.GraphCollections(t.Context(), units)
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("collections = %v, %v, want %v", got, err, want)
	}
}

func checkBatch(t *testing.T, s CollectionStore, u graph.Unit) {
	t.Helper()
	checkCollections(t, s, nil, nil)
	batch := make([]graph.Unit, graph.MaxBatch+1)
	for i := range batch {
		batch[i] = u
	}
	got, err := s.GraphCollections(t.Context(), batch[:graph.MaxBatch])
	if err != nil || !maps.Equal(got, map[graph.Unit]collection.Name{u: "payments"}) {
		t.Fatalf("full batch = %v, %v", got, err)
	}
	result, readErr := s.GraphCollections(t.Context(), batch)
	if result != nil || !errors.Is(readErr, graph.ErrInvalidQuery) {
		t.Fatalf("oversize batch = %v, %v", result, readErr)
	}
	bad := u
	bad.ID = "canary/invalid"
	result, readErr = s.GraphCollections(t.Context(), []graph.Unit{u, bad})
	if result != nil || !errors.Is(readErr, graph.ErrInvalidUnit) ||
		readErr.Error() != graph.ErrInvalidUnit.Error() {
		t.Fatalf("invalid batch = %v, %v", result, readErr)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	result, readErr = s.GraphCollections(ctx, []graph.Unit{u})
	if result != nil || !errors.Is(readErr, context.Canceled) {
		t.Fatalf("canceled read = %v, %v", result, readErr)
	}
}

// CheckMissingCollection checks a restored membership with no matching collection or unit.
func CheckMissingCollection(t *testing.T, s CollectionStore, ns namespace.Namespace, id workspace.ID) {
	t.Helper()
	checkCollections(t, s, []graph.Unit{{Namespace: ns.Name, Tool: "opentofu", ID: string(id)}}, nil)
}
