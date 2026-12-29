//go:build e2e

package e2e_test

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
)

// testPromotion checks ADR 298 step 9a. The two resource markers and a
// blocked backup read put the three operations across the same failover.
func testPromotion(t *testing.T, now func() time.Time) {
	t.Helper()

	const (
		instances = 3
		step      = "9a primary promotion"
	)

	n, err := e2e.Instances()
	if err != nil {
		t.Fatal(err)
	}
	if n < instances {
		t.Skip("run make e2e-ha with E2E_INSTANCES=3")
	}

	ctx := t.Context()
	pair := newPostgresPair(t)
	tools := promotionTools(t)
	env, routes := e2e.NewFailoverEnv(ctx, t, pair.primary.url(), instances)
	cluster := env.HA(t)
	haWaitReadiness(ctx, t, cluster, http.StatusOK)
	project := haNewOutageProject(ctx, t, env, tools, haOutageSpec{name: "hapromotion", sleep: haWork})
	env.Recorder.SetStep(step)
	runs := project.startBoth(ctx, t)
	haWaitForFiles(ctx, t, project.pulumiMarker, project.tofuMarker)

	backupID, operation := blockBackupRead(t, env)
	select {
	case <-runs.up.done:
		t.Fatal("pulumi up ended before promotion")
	case <-runs.apply.done:
		t.Fatal("tofu apply ended before promotion")
	default:
	}

	stop := now()
	pair.promote(t)
	routes.First.ReconnectAt(pair.standby.port)
	routes.Others.ReconnectAt(pair.standby.port)
	measureFirstWrites(t, env, stop, now)
	haWaitReadiness(ctx, t, cluster, http.StatusOK)

	checkPromotedBackup(t, env, backupID, operation.id, now().Add(haLease+haBackupGrace))
	project.checkRecovery(t, runs, step, stop)
}

func promotionTools(t *testing.T) backupPair {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), installLimit)
	defer cancel()

	fetcher := sharedFetcher(t)
	pulumi, tofu := e2e.Pulumi(), e2e.OpenTofu()
	return pairBackupCLIs(
		installBackupCLIs(ctx, t, fetcher, pulumi, []string{pulumi.Single()}),
		installBackupCLIs(ctx, t, fetcher, tofu, []string{tofu.Single()}),
	)[0]
}

// blockBackupRead takes a lock on a table of the portable export, outside
// the claim and heartbeat paths. The old primary releases the lock when
// it stops. The transaction cannot commit or block the promoted standby.
func blockBackupRead(t *testing.T, env *e2e.Env) (string, haBackupOperation) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), haLease)
	defer cancel()

	conn := haConnect(ctx, t, env)
	if _, err := conn.Exec(ctx, "BEGIN; LOCK TABLE output_sharing_rule_outputs IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatalf("hold a table of the backup: %v", err)
	}

	id := haStartBackup(ctx, t, env)
	op := haWaitBackupClaim(ctx, t, conn, id)
	poll := time.NewTicker(haPollEvery)
	defer poll.Stop()
	const waiting = "SELECT EXISTS (SELECT 1 FROM pg_locks WHERE relation = 'output_sharing_rule_outputs'::regclass " +
		"AND mode = 'AccessShareLock' AND NOT granted AND pg_backend_pid() = ANY(pg_blocking_pids(pid)))"
	for {
		var blocked bool
		if err := conn.QueryRow(ctx, waiting).Scan(&blocked); err != nil {
			t.Fatalf("check the backup read: %v", err)
		}
		if blocked {
			return id, op
		}

		select {
		case <-ctx.Done():
			t.Fatal("the backup did not reach the locked table")
		case <-poll.C:
		}
	}
}

// checkPromotedBackup checks the same operation on the new primary. Another
// claim can increase the attempt count. No retry limit should be closer.
func checkPromotedBackup(t *testing.T, env *e2e.Env, backupID, operationID string, deadline time.Time) {
	t.Helper()

	ctx := t.Context()
	haWaitBackupSucceeded(ctx, t, env, backupID, deadline)
	conn := haConnect(ctx, t, env)
	op := haWaitBackupOperationEnd(ctx, t, conn, backupID, operationID)
	var failures, living, releases int64
	row := conn.QueryRow(
		ctx,
		"SELECT failures, living_expiries, deadline_releases FROM durable_operations WHERE id = $1",
		operationID,
	)
	if err := row.Scan(&failures, &living, &releases); err != nil {
		t.Fatalf("read the retry counts after promotion: %v", err)
	}
	if op.state != "succeeded" || op.expiries != 0 || failures != 0 || living != 0 || releases != 0 {
		t.Fatalf("backup operation %s: state %s, expiries %d, failures %d, living expiries %d, deadline releases %d, "+
			"want succeeded with all counts zero", op.id, op.state, op.expiries, failures, living, releases)
	}
}

// measureFirstWrites sends requests directly to each server. A slow server
// cannot hold up the probes of the other servers or hide behind the proxy.
func measureFirstWrites(t *testing.T, env *e2e.Env, stop time.Time, now func() time.Time) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), haOutageReady)
	defer cancel()

	cluster := env.HA(t)
	var probes sync.WaitGroup
	for i := range cluster.Size() {
		probes.Go(func() {
			req := e2e.InstanceRequest{
				Method: http.MethodPost, Path: "/api/server/namespaces",
				Header: http.Header{"Authorization": {"Bearer " + env.TokenA()}, "Content-Type": {"application/json"}},
				Body:   fmt.Sprintf(`{"name":"promoted%d"}`, i),
			}
			if firstWrite(ctx, t, cluster, i, req) {
				elapsed := now().Sub(stop).Round(time.Millisecond)
				t.Logf("instance %d: first successful write %s after the stop", i, elapsed)
			}
		})
	}
	probes.Wait()
}

func firstWrite(ctx context.Context, t *testing.T, cluster *e2e.HACluster, i int, req e2e.InstanceRequest) bool {
	t.Helper()

	poll := time.NewTicker(haPollEvery)
	defer poll.Stop()

	for {
		resp, err := cluster.Send(ctx, i, req)
		if err != nil || (resp.Status != http.StatusCreated && resp.Status != http.StatusServiceUnavailable) {
			t.Errorf("instance %d: create namespace after promotion: status %d, error %v", i, resp.Status, err)
			return false
		}
		if resp.Status == http.StatusCreated {
			return true
		}

		select {
		case <-ctx.Done():
			t.Errorf("instance %d did not accept a write after promotion: %v", i, ctx.Err())
			return false
		case <-poll.C:
		}
	}
}
