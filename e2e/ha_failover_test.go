//go:build e2e

package e2e_test

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
)

// ADR 298, decisions 3 and 12: one database round trip plus one readiness check.
const haSilentLimit = 30*time.Second + 2*time.Second

// TestHASilentDatabase checks step 9c against each server directly. A load
// balancer must not hide a server that waits for the host TCP timeout.
func TestHASilentDatabase(t *testing.T) {
	t.Parallel()

	n, err := e2e.Instances()
	if err != nil {
		t.Fatalf("instances: %v", err)
	}
	if n < 2 || e2e.PostgresURL() == "" {
		t.Skip("run make e2e-ha with DUSTPAN_TEST_POSTGRES_URL")
	}

	ctx := t.Context()
	env := e2e.NewEnvWithRealTimeSignIn(ctx, t, e2e.NoCLI(), e2e.StorePostgres)
	cluster := env.HA(t)
	haWaitReadiness(ctx, t, cluster, http.StatusOK)
	env.HoldDatabase(t)
	defer env.StartDatabase(t)

	// Start the writes while pooled connections are still live. The first
	// request must also be bounded, even before readiness detects the gap.
	var writes sync.WaitGroup
	for i := range cluster.Size() {
		writes.Go(func() {
			haCheckWritesRefused(ctx, t, env, cluster, i)
		})
	}
	writes.Wait()

	unready, cancel := context.WithTimeout(ctx, haSilentLimit)
	defer cancel()
	haWaitReadiness(unready, t, cluster, http.StatusServiceUnavailable)

	env.StartDatabase(t)
	haWaitReadiness(ctx, t, cluster, http.StatusOK)
}
