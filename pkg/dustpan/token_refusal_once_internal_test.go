package dustpan

import (
	"errors"
	"log/slog"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// refusalEntries returns the entries of refused access tokens in the server
// scope of the store of f.
func refusalEntries(t *testing.T, f *budgetFixture) []audit.Entry {
	t.Helper()

	f.cfg.tokenRefusals.wait(t.Context())

	store, ok := f.cfg.namespaceStore.(audit.Store)
	if !ok {
		t.Fatalf("namespace store %T keeps no audit entries", f.cfg.namespaceStore)
	}

	listing, err := store.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the server scope: %v", err)
	}

	var out []audit.Entry

	for i := range listing.Entries {
		if listing.Entries[i].Action == accesstoken.ActionAuthenticate {
			out = append(out, listing.Entries[i])
		}
	}

	return out
}

// countedRefusals returns the number of refusals that the audit of f counted:
// the entries, and the refusals that the limiter still holds with no entry.
func countedRefusals(t *testing.T, f *budgetFixture) int {
	t.Helper()

	total := len(refusalEntries(t, f))

	held := f.cfg.tokenRefusals.limiter.Drain()
	for i := range held {
		total += held[i].Suppressed
	}

	return total
}

// TestOneRefusedRequestWritesOneEntry proves that a request whose token is
// refused counts as exactly one refusal in the audit, although the server asks the chain
// for the principal twice. The failure gate keeps one answer for each request,
// so the decorator that is the Next of the gate sees the first ask only. The
// control builds the outside placement, a decorator around the gate, and
// shows that it counts two refusals for the same two asks. Layer: the wiring of
// newAccessTokenGates. Put the decorator around the gate and the first check
// fails with two refusals.
func TestOneRefusedRequestWritesOneEntry(t *testing.T) {
	t.Parallel()

	f := newBudgetFixture(t)
	f.ended.revoke(t)

	ctx := authgate.WithRequest(refusalCtx(t), budgetAddress)

	for range 2 {
		if _, err := f.chain.AuthenticateToken(ctx, f.valid); !errors.Is(err, identity.ErrUnauthenticated) {
			t.Fatalf("err = %v, want ErrUnauthenticated", err)
		}
	}

	if got := len(refusalEntries(t, &f)); got != 1 {
		t.Fatalf("a request that asked twice wrote %d entries, want 1", got)
	}

	if got := countedRefusals(t, &f); got != 1 {
		t.Fatalf("a request that asked twice counts as %d refusals, want 1", got)
	}

	// Control: the same two asks through a decorator outside the gate.
	outer := newBudgetFixture(t)
	outer.ended.revoke(t)

	env := newGateEnv(outer.cfg)

	gate, err := authgate.New(authgate.Config{
		Next: outer.tokens, Charge: accesstoken.LooksLikeSecret, Logger: slog.New(slog.DiscardHandler),
		Now: func() time.Time { return time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC) }, Failures: env.failures,
		Window: 0, CounterErrors: nil, Scope: "", Burst: 0, Refill: 0, Penalty: 0, MaxWaiting: 0, MaxSources: 0,
	})
	if err != nil {
		t.Fatalf("authgate: %v", err)
	}

	decorator := *env.refusals
	decorator.next = gate

	for range 2 {
		if _, err = decorator.AuthenticateToken(ctx, outer.valid); !errors.Is(err, identity.ErrUnauthenticated) {
			t.Fatalf("outside placement: err = %v, want ErrUnauthenticated", err)
		}
	}

	if got := countedRefusals(t, &outer); got != 2 {
		t.Fatalf(
			"the outside placement counts %d refusals for two asks, want 2: the control no longer shows the flaw",
			got,
		)
	}
}
