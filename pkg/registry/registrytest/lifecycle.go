package registrytest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

func testLifecycle(t *testing.T, h Harness) {
	t.Helper()
	f := homed(t, h, acme)
	checkLifecycle(t, h, f, provider("payments", v100))
	checkLifecycle(t, h, f, moduleRelease(addressModule, addressSystem))
	checkLifecycle(t, h, f, plugin("payments", "1.1.0"))
}

func checkLifecycle(t *testing.T, h Harness, f namespace.Fence, r registry.Release) {
	t.Helper()
	mustPublish(t, h, r, f)
	e := entry(acme)
	e.Action = "registry:manage"
	e.Reason = "broken release"
	move := registry.Move{Address: r.Address, Version: r.Version, Target: registry.Revoked}
	before := len(h.Entries(t, acme))
	if err := h.Store.Move(t.Context(), move, stale(f), e); !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("stale fence: %v", err)
	}
	if len(h.Entries(t, acme)) != before {
		t.Fatal("stale move wrote an entry")
	}
	for _, to := range targetsOf(r.Address.Kind) {
		move.Target = to
		for range 2 {
			if err := h.Store.Move(t.Context(), move, f, e); err != nil {
				t.Fatalf("move %s to %s: %v", r.Address.Kind, to, err)
			}
		}
		mustPublish(t, h, r, f)
		got, err := h.Store.Get(t.Context(), r.Address, r.Version)
		if err != nil || got.State != to {
			t.Fatalf("state after repeat = %v, %v", got.State, err)
		}
		checkMoveEntry(t, h, before, to)
		before++
		checkRefusals(t, h, f, move, e)
	}
	move.Target = registry.Deprecated
	if err := h.Store.Move(t.Context(), move, f, e); !errors.Is(err, registry.ErrRevoked) {
		t.Fatalf("move out of revoked: %v", err)
	}
}

// targetsOf returns the states that a release of kind moves through, in
// order: a provider and a module have no yank.
func targetsOf(kind registry.Kind) []registry.State {
	if kind == registry.KindPlugin {
		return []registry.State{registry.Deprecated, registry.Retracted, registry.Revoked}
	}

	return []registry.State{registry.Deprecated, registry.Revoked}
}

// checkNoYank requires that a yank of a provider or a module fails with
// registry.ErrYankUnsupported, keeps the state and writes no entry. The store
// refuses it even when the caller checked nothing.
func checkNoYank(t *testing.T, h Harness, f namespace.Fence, move registry.Move, e audit.Entry) {
	t.Helper()
	before := len(h.Entries(t, acme))
	move.Target = registry.Retracted
	if err := h.Store.Move(t.Context(), move, f, e); !errors.Is(err, registry.ErrYankUnsupported) {
		t.Fatalf("yank of a %s: %v", move.Address.Kind, err)
	}
	got, err := h.Store.Get(t.Context(), move.Address, move.Version)
	if err != nil || got.State != registry.Deprecated {
		t.Fatalf("state after a refused yank = %v, %v", got.State, err)
	}
	if len(h.Entries(t, acme)) != before {
		t.Fatal("refused yank wrote an entry in the store")
	}
}

func checkMoveEntry(t *testing.T, h Harness, before int, to registry.State) {
	t.Helper()
	entries := h.Entries(t, acme)
	if len(entries) != before+1 || entries[before].Reason != "broken release" || len(entries[before].Changes) != 1 ||
		entries[before].Changes[0].New != to.String() {
		t.Fatalf("audit after move to %s: %v", to, entries[before:])
	}
}

// checkReverseMove requires that a move of a retracted release back to
// deprecated fails with registry.ErrReverseMove, keeps the state and writes no
// entry. The service, not the store, writes the refused entry.
func checkReverseMove(t *testing.T, h Harness, f namespace.Fence, move registry.Move, e audit.Entry) {
	t.Helper()
	before := len(h.Entries(t, acme))
	move.Target = registry.Deprecated
	if err := h.Store.Move(t.Context(), move, f, e); !errors.Is(err, registry.ErrReverseMove) {
		t.Fatalf("reverse move: %v", err)
	}
	got, err := h.Store.Get(t.Context(), move.Address, move.Version)
	if err != nil || got.State != registry.Retracted {
		t.Fatalf("state after reverse move = %v, %v", got.State, err)
	}
	if len(h.Entries(t, acme)) != before {
		t.Fatal("reverse move wrote an entry in the store")
	}
}

// checkRefusals runs the refusal checks that apply after the move to
// move.Target: the reverse move of a retracted plugin, and the yank of a
// deprecated provider or module.
func checkRefusals(t *testing.T, h Harness, f namespace.Fence, move registry.Move, e audit.Entry) {
	t.Helper()
	if move.Target == registry.Retracted {
		checkReverseMove(t, h, f, move, e)
	}
	if move.Target == registry.Deprecated && move.Address.Kind != registry.KindPlugin {
		checkNoYank(t, h, f, move, e)
	}
}
