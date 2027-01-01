package server_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/stack"
)

// gateTarget is the collection payments or the stack web/prod of acme.
type gateTarget struct {
	remake func(ctx context.Context, st *sqlite.Store) error
	base   string
	// code is the error code of a write whose object is gone.
	code string
}

func gateTargets() map[string]gateTarget {
	return map[string]gateTarget{
		"collection": {remakeCollection, gateScopeURLs()["collection"], errcode.CollectionNotFound},
		"unit":       {remakeStack, gateScopeURLs()["unit"], errcode.UnitNotFound},
	}
}

func makeCollection(ctx context.Context, st *sqlite.Store) error {
	ns, err := st.GetNamespace(ctx, "acme")
	if err != nil {
		return fmt.Errorf("get the namespace: %w", err)
	}

	entry := gateTestEntry("collection:create")
	c := collection.Collection{
		CreatedAt: entry.At, ID: ident.NewID("col-"), Ref: collection.Ref{Namespace: "acme", Name: "payments"},
	}

	return st.CreateCollection(ctx, c, ns.Fence(), entry)
}

// remakeCollection deletes the collection payments and makes a new one with the name.
func remakeCollection(ctx context.Context, st *sqlite.Store) error {
	ns, err := st.GetNamespace(ctx, "acme")
	if err != nil {
		return fmt.Errorf("get the namespace: %w", err)
	}

	ref := collection.Ref{Namespace: "acme", Name: "payments"}
	if err = st.DeleteCollection(ctx, ref, ns.Fence(), gateTestEntry("collection:delete")); err != nil {
		return fmt.Errorf("delete the collection: %w", err)
	}

	return makeCollection(ctx, st)
}

// remakeStack deletes the stack web/prod and makes a new one with the name.
func remakeStack(ctx context.Context, st *sqlite.Store) error {
	ns, err := st.GetNamespace(ctx, "acme")
	if err != nil {
		return fmt.Errorf("get the namespace: %w", err)
	}

	ref, err := stack.ParseRef("acme", "web", "prod")
	if err != nil {
		return fmt.Errorf("parse the stack: %w", err)
	}

	entry := gateTestEntry("unit:delete")
	now := entry.At

	err = st.ForceDeleteStack(ctx, ref, ns.Fence(), inventory.Deletion{
		Entry: entry, PurgeAfter: now.Add(time.Hour),
	})
	if err != nil {
		return fmt.Errorf("delete the stack: %w", err)
	}

	return st.CreateStack(ctx, stack.Stack{
		NamespaceID: "", CreatedAt: now, UpdatedAt: now, Tags: map[string]string{}, Ref: ref,
		ID: stack.ID(ident.NewID("stk-")), Version: 0,
	}, ns.Fence())
}

// swappingGates runs swap one time after the read of the ID of the object and before
// the write.
type swappingGates struct {
	apiserver.GateConfig

	swap *func() error
}

func (g swappingGates) Expect(ctx context.Context, scope gate.Scope) (gate.Scope, error) {
	out, err := g.GateConfig.Expect(ctx, scope)
	if err != nil {
		return gate.Scope{}, fmt.Errorf("read the ID: %w", err)
	}

	if swap := *g.swap; swap != nil {
		*g.swap = nil

		if err := swap(); err != nil {
			return gate.Scope{}, err
		}
	}

	return out, nil
}

func TestGateKeyBeforeCollectionExists(t *testing.T) {
	t.Parallel()

	h := newOwnershipKeyEnv(t)
	item := gateScopeURLs()["collection"] + "/gates/one"
	put := gateCall{http.MethodPut, item, freezeGateDoc, ""}
	keyed := keyedGate{h: h, key: "before"}
	wantStatus(t, serveGate(t, keyed, put), http.StatusOK)
	wantStatus(t, serveGate(t, keyed, put), http.StatusOK)

	if err := makeCollection(t.Context(), h.env.store); err != nil {
		t.Fatalf("make the collection: %v", err)
	}

	wantStatus(t, serveGate(t, keyed, put), http.StatusUnprocessableEntity)
}

func TestGateKeyRefusesNewCollection(t *testing.T) {
	t.Parallel()

	var swap func() error

	h := newGateEnvWrapped(t, adminGates(), false, func(g apiserver.GateConfig) apiserver.GateConfig {
		return swappingGates{GateConfig: g, swap: &swap}
	})
	swap = func() error { return makeCollection(t.Context(), h.env.store) }
	item := gateScopeURLs()["collection"] + "/gates/one"
	put := gateCall{http.MethodPut, item, freezeGateDoc, ""}
	refused := serveGate(t, keyedGate{h: h, key: "new"}, put)
	wantStatus(t, refused, http.StatusNotFound)
	wantCode(t, refused, errcode.CollectionNotFound)
	wantStatus(t, serveGate(t, h, gateCall{http.MethodGet, item, "", ""}), http.StatusNotFound)
}

// TestGateKeyWritesOnlyToTheObjectItRead deletes the collection or the unit of a write
// with a key, and makes a new one, after the server read the ID and before it writes. The
// write answers 404 and the new object keeps its configuration.
func TestGateKeyWritesOnlyToTheObjectItRead(t *testing.T) {
	t.Parallel()

	for level, target := range gateTargets() {
		for _, res := range gateScenarioResources() {
			t.Run(level+"/"+res.segment, func(t *testing.T) {
				t.Parallel()

				testGateSwap(t, target, res)
			})
		}
	}
}

func testGateSwap(t *testing.T, target gateTarget, res gateScenarioResource) {
	t.Helper()

	var swap func() error

	h := newGateEnvWrapped(t, adminGates(), false, func(g apiserver.GateConfig) apiserver.GateConfig {
		return swappingGates{GateConfig: g, swap: &swap}
	})

	if err := makeCollection(t.Context(), h.env.store); err != nil {
		t.Fatalf("make the collection: %v", err)
	}

	item := target.base + "/" + res.segment
	if !res.single {
		item += "/one"
	}

	get := gateCall{http.MethodGet, item, "", ""}
	put := gateCall{http.MethodPut, item, res.doc, ""}
	remake := func() error { return target.remake(t.Context(), h.env.store) }

	swap = remake
	refused := serveGate(t, keyedGate{h: h, key: "set"}, put)
	wantStatus(t, refused, http.StatusNotFound)
	wantCode(t, refused, target.code)
	wantStatus(t, serveGate(t, h, get), http.StatusNotFound)

	// The new object gets the same configuration at the same version before the delete
	// of the old object writes.
	wantStatus(t, serveGate(t, h, put), http.StatusOK)

	swap = func() error {
		if err := remake(); err != nil {
			return err
		}

		wantStatus(t, serveGate(t, h, put), http.StatusOK)

		return nil
	}

	refused = serveGate(t, keyedGate{h: h, key: "delete"}, gateCall{http.MethodDelete, item, "", `"1"`})
	wantStatus(t, refused, http.StatusNotFound)
	wantStatus(t, serveGate(t, h, get), http.StatusOK)
}

// TestGateKeyFollowsTheUnitThroughARename proves that a rename keeps the answer of a
// key: the old name has no unit, and later has the same unit again.
func TestGateKeyFollowsTheUnitThroughARename(t *testing.T) {
	t.Parallel()

	h := newOwnershipKeyEnv(t)
	call := gateCall{http.MethodPut, gateScopeURLs()["unit"] + "/gates/one", freezeGateDoc, ""}
	keyed := keyedGate{h: h, key: "k"}

	first := serveGate(t, keyed, call)
	wantStatus(t, first, http.StatusOK)

	for _, names := range [][2]stack.Name{{"prod", "live"}, {"live", "prod"}} {
		renameGateStack(t, h.env.store, names[0], names[1])
		wantReplayOf(t, first, serveGate(t, keyed, call))
	}

	if err := remakeStack(t.Context(), h.env.store); err != nil {
		t.Fatalf("make the stack again: %v", err)
	}

	reused := serveGate(t, keyed, call)
	wantStatus(t, reused, http.StatusUnprocessableEntity)
	wantCode(t, reused, errcode.RequestIdempotencyKeyReused)
}

// renameGateStack gives the stack web/<from> the name <to>.
func renameGateStack(t *testing.T, st *sqlite.Store, from, to stack.Name) {
	t.Helper()

	ns, err := st.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("get the namespace: %v", err)
	}

	ref, err := stack.ParseRef("acme", "web", from.String())
	if err != nil {
		t.Fatalf("parse the stack: %v", err)
	}

	if err = st.RenameStack(t.Context(), ref, to, ns.Fence(), gateTestEntry("unit:rename")); err != nil {
		t.Fatalf("rename %s to %s: %v", from, to, err)
	}
}
