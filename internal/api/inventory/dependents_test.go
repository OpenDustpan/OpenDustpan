package inventory_test

import (
	"encoding/json"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/inventory"
	"opendustpan.org/opendustpan/pkg/graph"
)

func TestDeclaredDependentsWorkspace(t *testing.T) {
	t.Parallel()
	source := graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "ws-source"}
	follower := graph.Unit{Namespace: "acme", Tool: "pulumi", ID: "stack-visible"}
	since := time.Date(2026, time.August, 3, 12, 0, 0, 0, time.UTC)
	var walk graph.WalkResult
	walk.Start.Unit = source
	walk.Start.Facts.Name = "source"
	walk.Complete = graph.Completeness{Since: since, Hidden: 2, Truncated: true}
	walk.Nodes = []graph.Node{{
		Unit: follower, Hops: 1,
		Facts: graph.Facts{Name: "web/visible", Collection: "private", Owners: []string{"canary"}, Deleted: false},
	}}
	walk.Edges = []graph.Edge{{
		Source: source, Dependent: follower, Kind: "follows", Evidence: "declared",
		LastSeen: since.Add(time.Hour), Ambiguous: false,
	}}
	count := int64(37)
	doc, err := inventory.ProjectDeclarations(&walk, &count)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"since":"2026-08-03T12:00:00Z","resourceCount":37,"scope":"declaredFollowers","edges":[{"lastSeen":"2026-08-03T13:00:00Z","kind":"follows","evidence":"declared","tool":"Pulumi","namespace":"acme","unitID":"stack-visible","name":"web/visible","blocking":false}],"hidden":2,"truncated":true,"complete":false}`
	if string(data) != want {
		t.Errorf("workspace dependents = %s, want %s", data, want)
	}
}
