package storetest

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/graph/owners"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/objectcontext"
	"opendustpan.org/opendustpan/pkg/objectcontext/objectcontexttest"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// CheckContextBatch reads both sources at the batch limit. The same collection
// name and unit ID in another namespace must not select the rows of acme.
func CheckContextBatch(ctx context.Context, t *testing.T, h objectcontexttest.Harness, statements *[]string) {
	t.Helper()
	fence := h.Namespace(t, "acme")
	beta := seedContext(ctx, t, h, objectcontext.NamespaceRef("beta"))
	h.Collection(t, "acme", "web")
	h.Collection(t, "beta", "web")
	web := seedContextEntry(ctx, t, h, objectcontext.CollectionRef("acme", "Web"), fence)
	// A second collection of acme with context. A read of web must not
	// select it.
	h.Collection(t, "acme", "api")
	seedContextEntry(ctx, t, h, objectcontext.CollectionRef("acme", "api"), fence)
	u := graph.Unit{Namespace: "acme", Tool: workspace.InventoryTool, ID: "ws-1"}
	h.Unit(t, u)
	ref := objectcontext.UnitRef(u)
	api := seedContextEntry(ctx, t, h, ref, fence)
	var output objectcontext.Output
	output.SchemaVersion = 1
	output.Owners = []string{"group:canary"}
	output.Resources = map[string]objectcontext.Fields{"web": output.Fields}
	item := objectcontext.OutputItem{ID: "sv-1", Seq: 1}
	const timestamp = 1_700_000_000_000
	entries := output.Entries(u, "readme", item.ID, time.UnixMilli(timestamp).UTC())
	if err := h.Store.ReplaceOutput(ctx, ref, item, entries, fence); err != nil {
		t.Fatalf("ReplaceOutput: %v", err)
	}

	other := u
	other.Namespace = "beta"
	refs := []objectcontext.Ref{
		ref,
		objectcontext.UnitRef(other),
		web.Object,
		beta.Object,
		objectcontext.CollectionRef("beta", "Web"),
	}
	for len(refs) < objectcontext.MaxBatch-1 {
		refs = append(refs, objectcontext.NamespaceRef("absent"))
	}
	refs = append(refs, ref)
	*statements = nil
	got, err := h.Store.Entries(ctx, refs)
	if err != nil {
		t.Fatalf("Entries: %v", err)
	}
	checkContextBatchSQL(t, *statements)
	want := []objectcontext.Entry{api, entries[0], web, beta, api, entries[0]}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Entries = %+v, want %+v", got, want)
	}

	mixed := []objectcontext.Ref{web.Object, objectcontext.ResourceRef(u, "missing"), ref}
	got, err = h.Store.Entries(ctx, mixed)
	if err != nil || !reflect.DeepEqual(got, []objectcontext.Entry{web, api, entries[0]}) {
		t.Errorf("mixed Entries = %+v, %v, want collection then both unit sources", got, err)
	}

	checkContextTool(ctx, t, h.Store, u, entries)

	// One reference over the limit is refused before any read.
	oversized := append(slices.Clone(refs), ref)
	*statements = nil
	got, err = h.Store.Entries(ctx, oversized)
	if got != nil || !errors.Is(err, objectcontext.ErrInvalidObject) || len(*statements) != 0 {
		t.Errorf("oversized Entries = %d entries, %v, %d statements, want invalid object and no read",
			len(got), err, len(*statements))
	}
}

// Two tools can use the same opaque ID. Only the tool on the stored row
// can read the unit and resource fields or supply the graph owners.
func checkContextTool(
	ctx context.Context,
	t *testing.T,
	store objectcontext.Store,
	u graph.Unit,
	entries []objectcontext.Entry,
) {
	t.Helper()
	other := u
	other.Tool = "pulumi"
	foreign := objectcontext.UnitRef(other)
	ns := objectcontext.NamespaceRef(u.Namespace)
	chains := map[graph.Unit][]objectcontext.Ref{
		u:     {objectcontext.UnitRef(u), ns},
		other: {foreign, ns},
	}
	got, err := owners.Read(ctx, store, chains)
	if err != nil || len(got) != 2 || !reflect.DeepEqual(got[u], entries[0].Fields.Owners) || len(got[other]) != 0 {
		t.Errorf("graph owners crossed tools or lost the matching owner: %v", err)
	}
	for name, refs := range map[string][]objectcontext.Ref{
		"batch": {foreign},
		"mixed": {foreign, objectcontext.ResourceRef(other, "web")},
	} {
		rows, readErr := store.Entries(ctx, refs)
		if readErr != nil || len(rows) != 0 {
			t.Errorf("%s: got %d foreign entries, %v", name, len(rows), readErr)
		}
	}
	rows, err := store.Entries(ctx, []objectcontext.Ref{objectcontext.ResourceRef(u, "web")})
	if err != nil || !reflect.DeepEqual(rows, entries[1:]) {
		t.Errorf("matching resource: got %d entries, %v", len(rows), err)
	}
}
