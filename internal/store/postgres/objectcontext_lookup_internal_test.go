package postgres

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestContextNamespaceLookupHostile sends hostile states straight to the
// namespace lookup of one Entries read, as if every other layer failed.
func TestContextNamespaceLookupHostile(t *testing.T) {
	t.Parallel()

	s := agentChecksIsolated(t)

	t.Run("an error is not stored as a miss", func(t *testing.T) {
		t.Parallel()

		ids := make(contextNamespaces)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		if _, err := ids.lookup(ctx, s.queries, "acme"); err == nil {
			t.Fatal("lookup on a canceled read = nil error, want the read error")
		}

		if len(ids) != 0 {
			t.Fatalf("lookup stored %v after a failed read, want nothing", ids)
		}
	})

	t.Run("a result for one name does not answer for another", func(t *testing.T) {
		t.Parallel()

		ids := contextNamespaces{"acme": {id: "ns-forged", found: true}}

		got, err := ids.lookup(t.Context(), s.queries, namespace.Name("beta"))
		if err != nil {
			t.Fatalf("lookup: %v", err)
		}

		if got.found || got.id != "" {
			t.Fatalf("lookup of beta = %+v, want a miss from the database", got)
		}
	})

	t.Run("a stored result answers only for its own name", func(t *testing.T) {
		t.Parallel()

		want := contextNamespaceResult{id: "ns-stored", found: true}
		ids := contextNamespaces{"acme": want}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		got, err := ids.lookup(ctx, s.queries, namespace.Name("acme"))
		if err != nil || got != want {
			t.Fatalf("lookup of acme = %+v, %v; want the stored result with no read", got, err)
		}

		if _, err := ids.lookup(ctx, s.queries, namespace.Name("Acme")); err == nil {
			t.Fatal("lookup of Acme used the result of acme, want its own read")
		}
	})
}
