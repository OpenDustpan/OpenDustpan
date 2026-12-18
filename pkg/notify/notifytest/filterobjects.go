package notifytest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// filterUnitStore is the part of a SQL store that makes, renames and deletes
// the units and the collections that RunFilterObjects reads through
// notify.FilterObjects.
type filterUnitStore interface {
	CreateWorkspace(ctx context.Context, w workspace.Workspace, fence namespace.Fence) error
	DeleteWorkspace(ctx context.Context, ref workspace.Ref, fence namespace.Fence, d inventory.Deletion) error
	CreateStack(ctx context.Context, st stack.Stack, fence namespace.Fence) error
	RenameStack(ctx context.Context, oldRef stack.Ref, newName stack.Name, fence namespace.Fence, e audit.Entry) error
	CreateCollection(ctx context.Context, c collection.Collection, fence namespace.Fence, e audit.Entry) error
	DeleteCollection(ctx context.Context, ref collection.Ref, fence namespace.Fence, e audit.Entry) error
	SetUnitCollection(ctx context.Context, m collection.Move, fence namespace.Fence, e audit.Entry) error
}

// RunFilterObjects executes the conformance suite of notify.FilterObjects. It
// reads h.Objects, makes units and collections through h.Units and makes
// namespaces through h.Domain. Each case sends the port an ID that must not
// reach an entity of the scope, as if every other layer had failed.
func RunFilterObjects(t *testing.T, newHarness Factory) {
	t.Helper()

	cases := []struct {
		name string
		run  func(t *testing.T, h Harness)
	}{
		{"a unit answers its ID, its tool and its reference", testFilterUnit},
		{"a unit answers the ID of its collection", testFilterUnitCollection},
		{"a renamed unit keeps its ID and answers its new reference", testFilterUnitRename},
		{"a deleted unit and a unit made again with its name do not answer the old ID", testFilterUnitRemade},
		{"a unit or a collection of another namespace is ErrNotFound", testFilterOtherNamespace},
		{"a scope with the name and another ID is ErrNotFound", testFilterOtherScopeID},
		{"a name, a reference or an unknown ID is ErrNotFound", testFilterNotAnID},
		{"the server scope is ErrInvalid", testFilterServerScope},
		{"a collection answers its reference until it is deleted", testFilterCollection},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t, newHarness(t))
		})
	}
}

// filterAt is the time of each row that the suite makes.
var filterAt = time.UnixMilli(1_700_000_000_000).UTC()

func filterScope(t *testing.T, h Harness, name namespace.Name) (notify.Scope, namespace.Fence) {
	t.Helper()

	fence, err := h.Domain.CreateNamespace(t.Context(), name)
	if err != nil {
		t.Fatalf("make namespace %s: %v", name, err)
	}

	return scopeFor(name), fence
}

func collectionEntry(t *testing.T, id string) notify.ObjectEntry {
	t.Helper()

	e, err := notify.NewObjectEntry(notify.EntryCollection, id)
	if err != nil {
		t.Fatalf("collection entry %s: %v", id, err)
	}

	return e
}

func filterEntry(ns namespace.Name, object string) audit.Entry {
	e := entry(ns)
	e.At = filterAt
	e.Action = "unit:manage"
	e.Object = object

	return e
}

func makeFilterWorkspace(t *testing.T, h Harness, fence namespace.Fence, name string) string {
	t.Helper()

	wn, err := workspace.ParseName(name)
	if err != nil {
		t.Fatalf("workspace name %q: %v", name, err)
	}

	w := workspace.Workspace{
		NamespaceID: "", InCollection: false, CreatedAt: filterAt, UpdatedAt: filterAt,
		Lock:        workspace.Lock{TokenID: "", JobID: "", LockedAt: time.Time{}, ID: "", Holder: "", Reason: ""},
		LastRelease: workspace.NoRelease(), ID: workspace.ID(ident.NewID("ws-")),
		Ref: workspace.Ref{Namespace: fence.Namespace, Name: wn}, Revision: 1,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
		Origin:    identity.StateOrigin{Job: "", Commit: ""},
	}

	if err = h.Units.CreateWorkspace(t.Context(), w, fence); err != nil {
		t.Fatalf("make workspace %s: %v", name, err)
	}

	return w.ID.String()
}

func deleteFilterWorkspace(t *testing.T, h Harness, fence namespace.Fence, name string) {
	t.Helper()

	d := inventory.Deletion{PurgeAfter: filterAt.Add(time.Hour), Entry: filterEntry(fence.Namespace, name)}
	ref := workspace.Ref{Namespace: fence.Namespace, Name: workspace.Name(name)}

	if err := h.Units.DeleteWorkspace(t.Context(), ref, fence, d); err != nil {
		t.Fatalf("delete workspace %s: %v", name, err)
	}
}

func makeFilterStack(t *testing.T, h Harness, fence namespace.Fence, project, name string) string {
	t.Helper()

	ref, err := stack.ParseRef(fence.Namespace.String(), project, name)
	if err != nil {
		t.Fatalf("stack ref %s/%s: %v", project, name, err)
	}

	st := stack.Stack{
		CreatedAt: filterAt, UpdatedAt: filterAt, Tags: nil, Ref: ref, ID: stack.ID(ident.NewID("stk-")),
		NamespaceID: "", Version: 0,
	}

	if err = h.Units.CreateStack(t.Context(), st, fence); err != nil {
		t.Fatalf("make stack %s/%s: %v", project, name, err)
	}

	return st.ID.String()
}

func makeFilterCollection(t *testing.T, h Harness, fence namespace.Fence, name string) collection.Ref {
	t.Helper()

	ref := collection.Ref{Namespace: fence.Namespace, Name: collection.Name(name)}
	c := collection.Collection{CreatedAt: filterAt, ID: ident.NewID("col-"), Ref: ref}

	if err := h.Units.CreateCollection(t.Context(), c, fence, filterEntry(fence.Namespace, ref.String())); err != nil {
		t.Fatalf("make collection %s: %v", ref, err)
	}

	return ref
}

func moveFilterUnit(
	t *testing.T, h Harness, fence namespace.Fence, unit collection.UnitRef, to collection.Ref, toID string,
) {
	t.Helper()

	m := collection.Move{Unit: unit, From: "", To: to, ToID: toID, EndsLock: false}
	if err := h.Units.SetUnitCollection(t.Context(), m, fence, filterEntry(fence.Namespace, unit.String())); err != nil {
		t.Fatalf("move %s into %s: %v", unit, to, err)
	}
}

func wantFilterNotFound(t *testing.T, what string, err error) {
	t.Helper()

	if !errors.Is(err, notify.ErrNotFound) {
		t.Errorf("%s: err = %v, want notify.ErrNotFound", what, err)
	}
}

func testFilterUnit(t *testing.T, h Harness) {
	scope, fence := filterScope(t, h, shop)
	ws := makeFilterWorkspace(t, h, fence, "network")
	st := makeFilterStack(t, h, fence, "web", "prod")

	for _, tc := range []struct {
		id, tool, ref string
	}{
		{ws, notify.ToolOpenTofu, "opentofu:shop/network"},
		{st, notify.ToolPulumi, "pulumi:shop/web/prod"},
	} {
		got, err := h.Objects.FilterUnit(t.Context(), scope, tc.id)
		if err != nil {
			t.Fatalf("FilterUnit(%s): %v", tc.id, err)
		}

		want := notify.FilterUnit{ID: tc.id, Tool: tc.tool, Reference: tc.ref, CollectionID: ""}
		if got != want {
			t.Errorf("FilterUnit(%s) = %+v, want %+v", tc.id, got, want)
		}
	}
}

func testFilterUnitCollection(t *testing.T, h Harness) {
	scope, fence := filterScope(t, h, shop)
	ws := makeFilterWorkspace(t, h, fence, "network")
	colID := ident.NewID("col-")

	// The suite makes the collection with a known ID, so it can compare the
	// answer with that ID.
	known := collection.Ref{Namespace: fence.Namespace, Name: collection.Name("edge")}
	c := collection.Collection{CreatedAt: filterAt, ID: colID, Ref: known}

	if err := h.Units.CreateCollection(t.Context(), c, fence, filterEntry(fence.Namespace, known.String())); err != nil {
		t.Fatalf("make collection %s: %v", known, err)
	}

	unit := collection.UnitRef{Namespace: fence.Namespace, Tool: notify.ToolOpenTofu, Name: "network"}
	moveFilterUnit(t, h, fence, unit, known, colID)

	got, err := h.Objects.FilterUnit(t.Context(), scope, ws)
	if err != nil {
		t.Fatalf("FilterUnit: %v", err)
	}

	if got.CollectionID != colID {
		t.Errorf("collection of the unit = %q, want %q", got.CollectionID, colID)
	}
}

func testFilterUnitRename(t *testing.T, h Harness) {
	scope, fence := filterScope(t, h, shop)
	id := makeFilterStack(t, h, fence, "web", "prod")

	old, err := stack.ParseRef(shop.String(), "web", "prod")
	if err != nil {
		t.Fatalf("stack ref: %v", err)
	}

	if err = h.Units.RenameStack(t.Context(), old, stack.Name("live"), fence,
		filterEntry(shop, "pulumi:shop/web/prod")); err != nil {
		t.Fatalf("rename stack: %v", err)
	}

	got, err := h.Objects.FilterUnit(t.Context(), scope, id)
	if err != nil {
		t.Fatalf("FilterUnit after the rename: %v", err)
	}

	if got.ID != id || got.Reference != "pulumi:shop/web/live" {
		t.Errorf("FilterUnit after the rename = %+v, want ID %s and reference pulumi:shop/web/live", got, id)
	}

	e, err := notify.NewObjectEntry(notify.EntryUnit, id)
	if err != nil {
		t.Fatalf("unit entry: %v", err)
	}

	if ref, refErr := h.Objects.FilterReference(t.Context(), scope, e); refErr != nil || ref != "pulumi:shop/web/live" {
		t.Errorf("FilterReference after the rename = %q, %v; want pulumi:shop/web/live", ref, refErr)
	}
}

func testFilterUnitRemade(t *testing.T, h Harness) {
	scope, fence := filterScope(t, h, shop)
	old := makeFilterWorkspace(t, h, fence, "network")
	deleteFilterWorkspace(t, h, fence, "network")

	_, err := h.Objects.FilterUnit(t.Context(), scope, old)
	wantFilterNotFound(t, "a deleted unit", err)

	again := makeFilterWorkspace(t, h, fence, "network")
	if again == old {
		t.Fatalf("the unit made again has the old ID %s", old)
	}

	_, err = h.Objects.FilterUnit(t.Context(), scope, old)
	wantFilterNotFound(t, "the ID of a unit made again", err)

	got, err := h.Objects.FilterUnit(t.Context(), scope, again)
	if err != nil || got.ID != again {
		t.Errorf("FilterUnit(new unit) = %+v, %v; want the new ID %s", got, err, again)
	}
}

func testFilterOtherNamespace(t *testing.T, h Harness) {
	scope, _ := filterScope(t, h, shop)
	_, otherFence := filterScope(t, h, other)
	ws := makeFilterWorkspace(t, h, otherFence, "network")
	colID := ident.NewID("col-")
	known := collection.Ref{Namespace: other, Name: collection.Name("edge")}

	if err := h.Units.CreateCollection(t.Context(), collection.Collection{CreatedAt: filterAt, ID: colID, Ref: known},
		otherFence, filterEntry(other, known.String())); err != nil {
		t.Fatalf("make collection %s: %v", known, err)
	}

	_, err := h.Objects.FilterUnit(t.Context(), scope, ws)
	wantFilterNotFound(t, "a unit of another namespace", err)

	_, err = h.Objects.FilterReference(t.Context(), scope, collectionEntry(t, colID))
	wantFilterNotFound(t, "a collection of another namespace", err)
}

func testFilterOtherScopeID(t *testing.T, h Harness) {
	_, fence := filterScope(t, h, shop)
	ws := makeFilterWorkspace(t, h, fence, "network")
	stale := notify.NewNamespaceScope(namespace.NewID(), shop)

	_, err := h.Objects.FilterUnit(t.Context(), stale, ws)
	wantFilterNotFound(t, "a scope with the name of the namespace and another ID", err)
}

func testFilterNotAnID(t *testing.T, h Harness) {
	scope, fence := filterScope(t, h, shop)
	makeFilterWorkspace(t, h, fence, "network")
	makeFilterCollection(t, h, fence, "core")

	for _, id := range []string{
		"network", "opentofu:shop/network", "opentofu:shop/*", "shop/core", "core", "",
		"ws-" + strings.Repeat("a", 80), "ws-doesnotexist", "col-doesnotexist", "ws-a'b", "ws-a\nb",
	} {
		_, err := h.Objects.FilterUnit(t.Context(), scope, id)
		wantFilterNotFound(t, "FilterUnit("+ident.Echo(id)+")", err)

	}
}

func testFilterServerScope(t *testing.T, h Harness) {
	_, fence := filterScope(t, h, shop)
	ws := makeFilterWorkspace(t, h, fence, "network")

	if _, err := h.Objects.FilterUnit(t.Context(), notify.ServerScope(), ws); !errors.Is(err, notify.ErrInvalid) {
		t.Errorf("FilterUnit(server scope) err = %v, want notify.ErrInvalid", err)
	}

	_, err := h.Objects.FilterReference(t.Context(), notify.ServerScope(), collectionEntry(t, "col-a"))
	if !errors.Is(err, notify.ErrInvalid) {
		t.Errorf("FilterReference(server scope) err = %v, want notify.ErrInvalid", err)
	}

	if _, err = h.Objects.FilterReference(t.Context(), scopeFor(shop), notify.ObjectEntry{}); !errors.Is(err,
		notify.ErrInvalid) {
		t.Errorf("FilterReference(the zero entry) err = %v, want notify.ErrInvalid", err)
	}
}

func testFilterCollection(t *testing.T, h Harness) {
	scope, fence := filterScope(t, h, shop)
	ref := collection.Ref{Namespace: shop, Name: collection.Name("core")}
	id := ident.NewID("col-")

	if err := h.Units.CreateCollection(t.Context(), collection.Collection{CreatedAt: filterAt, ID: id, Ref: ref},
		fence, filterEntry(shop, ref.String())); err != nil {
		t.Fatalf("make collection: %v", err)
	}

	got, err := h.Objects.FilterReference(t.Context(), scope, collectionEntry(t, id))
	if err != nil || got != "shop/core" {
		t.Fatalf("FilterReference = %q, %v; want shop/core", got, err)
	}

	if err = h.Units.DeleteCollection(t.Context(), ref, fence, filterEntry(shop, ref.String())); err != nil {
		t.Fatalf("delete collection: %v", err)
	}

	makeFilterCollection(t, h, fence, "core")

	_, err = h.Objects.FilterReference(t.Context(), scope, collectionEntry(t, id))
	wantFilterNotFound(t, "the ID of a collection made again", err)
}
