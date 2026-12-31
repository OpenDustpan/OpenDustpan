//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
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

// testStalePrimary checks ADR 298 step 9b. Only instance zero follows the
// stale route. Its calls bypass the HTTP proxy so another instance cannot
// answer for it.
func testStalePrimary(t *testing.T) {
	t.Parallel()

	const instances = 3

	n, err := e2e.Instances()
	if err != nil {
		t.Fatal(err)
	}
	if n < instances {
		t.Skip("run make e2e-ha with E2E_INSTANCES=3")
	}

	ctx := t.Context()
	pair := newPostgresPair(t)
	env, routes := e2e.NewFailoverEnv(ctx, t, pair.primary.url(), instances)
	cluster := env.HA(t)
	haWaitReadiness(ctx, t, cluster, http.StatusOK)
	before := cluster.IDs(0)

	pair.promote(t)
	routes.Others.ReconnectAt(pair.standby.port)
	routes.First.ReconnectAt(pair.standby.port)
	haWaitReadiness(ctx, t, cluster, http.StatusOK)

	pair.restartReadOnly(t)
	routes.First.ReconnectAt(pair.primary.port)
	waitForReadOnly(t, cluster)
	checkNamespaceWrite(t, env, 0, "staleroute", http.StatusServiceUnavailable)
	checkNamespaceWrite(t, env, 1, "goodroute", http.StatusCreated)

	// The default pool health check period is ten seconds. Restore only
	// the route for new connections, leaving the server to recover itself.
	const healthPeriod = 10 * time.Second
	recovery, cancel := context.WithTimeout(ctx, healthPeriod)
	defer cancel()

	routes.First.PointAt(pair.standby.port)
	haWaitReadiness(recovery, t, cluster, http.StatusOK)
	checkNamespaceWrite(t, env, 0, "staleroute", http.StatusCreated)

	if after := cluster.IDs(0); len(before) != 1 || !slices.Equal(before, after) {
		t.Fatalf("instance zero changed processes or has no ID: before %v, after %v", before, after)
	}
}

func waitForReadOnly(t *testing.T, cluster *e2e.HACluster) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), haOutageReady)
	defer cancel()
	poll := time.NewTicker(haPollEvery)
	defer poll.Stop()

	for {
		resp, err := cluster.Send(ctx, 0, e2e.InstanceRequest{
			Method: http.MethodGet, Path: "/health/ready", Header: nil, Body: "",
		})
		var health struct {
			Failed []string `json:"failed"`
		}
		if err == nil && resp.Status == http.StatusServiceUnavailable &&
			json.Unmarshal([]byte(resp.Body), &health) == nil && slices.Contains(health.Failed, "store-read-only") {
			return
		}

		select {
		case <-ctx.Done():
			t.Fatalf("instance zero did not report store-read-only: status %d, failed %v, error %v",
				resp.Status, health.Failed, err)
		case <-poll.C:
		}
	}
}

func checkNamespaceWrite(t *testing.T, env *e2e.Env, i int, name string, want int) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), haSilentLimit)
	defer cancel()

	resp, err := env.HA(t).Send(ctx, i, e2e.InstanceRequest{
		Method: http.MethodPost, Path: "/api/server/namespaces",
		Header: http.Header{"Authorization": {"Bearer " + env.TokenA()}, "Content-Type": {"application/json"}},
		Body:   `{"name":"` + name + `"}`,
	})
	if err != nil || resp.Status != want {
		t.Fatalf("instance %d: create namespace: status %d, error %v, want %d", i, resp.Status, err, want)
	}
}
