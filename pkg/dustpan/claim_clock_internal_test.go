package dustpan

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// errClaimClock is the failure of the database clock of the tests.
var errClaimClock = errors.New("the clock of the database does not answer")

// noClockClaims is a claim store that cannot read the clock of its database.
type noClockClaims struct{ workspace.ClaimStore }

// failingClockClaims is a claim store whose clock of the database fails.
type failingClockClaims struct{ workspace.ClaimStore }

// DatabaseNow implements blob.DatabaseClock.
func (failingClockClaims) DatabaseNow(context.Context) (time.Time, error) {
	return time.Time{}, errClaimClock
}

// claimClockSettings returns the settings of a built-in store with no jobs.
func claimClockSettings(t *testing.T) *settings {
	t.Helper()

	st, err := OpenStore(t.Context(), "sqlite:"+sqlitetest.Path(t))
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close the database: %v", closeErr)
		}
	})

	cfg := defaultSettings()
	WithBuiltinStore(st)(cfg)

	if applyErr := applyBuiltinStore(cfg); applyErr != nil {
		t.Fatalf("apply the built-in store: %v", applyErr)
	}

	cfg.jobStore = nil

	return cfg
}

// TestClaimRegistryTakesTheClockOfTheStore proves that the server gives the leases the
// clock of the claim store and not its own, and that a store with no such clock gets no
// registry.
func TestClaimRegistryTakesTheClockOfTheStore(t *testing.T) {
	t.Parallel()

	cfg := claimClockSettings(t)

	store, ok := cfg.workspaceStore.(workspace.ClaimStore)
	if !ok {
		t.Fatal("the built-in store keeps no claims")
	}

	var svc services

	registry, err := newClaimRegistry(cfg, svc, failingClockClaims{ClaimStore: store})
	if err != nil {
		t.Fatalf("newClaimRegistry = %v", err)
	}

	fence := namespace.Fence{Namespace: "acme", FailoverVersion: 1}
	if _, err = registry.ExpireLeases(t.Context(), fence, 1); !errors.Is(err, errClaimClock) {
		t.Fatalf("ExpireLeases = %v, want the error of the clock of the store", err)
	}

	if _, err = newClaimRegistry(cfg, svc, noClockClaims{ClaimStore: store}); !errors.Is(err, ErrMissingOption) {
		t.Fatalf("newClaimRegistry with no clock = %v, want ErrMissingOption", err)
	}
}
