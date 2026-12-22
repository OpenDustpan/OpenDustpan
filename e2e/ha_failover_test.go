//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/e2e"
)

const (
	// haFailoverGap is the time between the stop of the primary and the
	// promotion of the standby. It is longer than the lease of a durable
	// operation, so the claim of the running operation expires in the gap.
	haFailoverGap = haLease + 10*time.Second
	// haFirstWrite bounds the wait for the first write of each instance after
	// the promotion.
	haFirstWrite = 30 * time.Second
	// haStaleReady bounds the time that an instance needs to turn ready after
	// its database name points at the primary again: one health check period of
	// the pool, 10 s, and the time of the probes.
	haStaleReady = 20 * time.Second
	// haHeldAnswer bounds the answer of a request while the database is silent:
	// the client deadline of a database round trip, 30 s, and the timeout of the
	// readiness probe with a margin.
	haHeldAnswer = 45 * time.Second
	// haReadOnlyCheck is the name of the readiness check that a database that
	// refuses writes fails.
	haReadOnlyCheck = "store-read-only"
)

// TestHighAvailabilityFailover is step 9 of the high availability exit test:
// the database fails over while the installation works. It runs three
// instances on a PostgreSQL primary with a synchronous standby that the test
// starts from the binaries in DUSTPAN_TEST_PG_BIN, and it skips without that
// variable. It runs for the newest pair of CLI versions: the versions differ
// in their retries, and step 7 measures those for each pair.
//
// The parts run in order: the promotion of the standby (9a), one instance
// whose database name still points at the old primary (9b), and a database
// that stops answering and closes no connection (9c).
func TestHighAvailabilityFailover(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skipf("the high availability suite needs Linux, not %s", runtime.GOOS)
	}

	instances, err := e2e.Instances()
	if err != nil {
		t.Fatalf("instances: %v", err)
	}

	if instances < 2 {
		t.Skip("needs E2E_INSTANCES above 1: run make e2e-ha")
	}

	bin := e2e.PGBinDir()
	if bin == "" {
		t.Skip(e2e.PGPairSkipReason())
	}

	pulumiVersions := e2e.Pulumi().Versions()
	tofuVersions := e2e.OpenTofu().Versions()

	if len(pulumiVersions) == 0 || len(tofuVersions) == 0 {
		t.Fatal("each tool needs at least one version in its matrix")
	}

	fetcher := sharedFetcher(t)
	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	pair := pairBackupCLIs(
		installBackupCLIs(installCtx, t, fetcher, e2e.Pulumi(), pulumiVersions[len(pulumiVersions)-1:]),
		installBackupCLIs(installCtx, t, fetcher, e2e.OpenTofu(), tofuVersions[len(tofuVersions)-1:]),
	)[0]

	t.Run(pair.name, func(t *testing.T) {
		t.Parallel()
		runFailover(t, pair, bin)
	})
}

// runFailover runs the parts of step 9 in order on one cluster and one
// database pair.
func runFailover(t *testing.T, pair backupPair, bin string) {
	t.Helper()

	env, database := e2e.NewEnvWithPGPair(t.Context(), t, pair.tofu, bin)

	t.Logf("pulumi %s with tofu %s on %d instances", pair.pulumi.Version, pair.tofu.Version, env.HA(t).Size())

	t.Run("9a promotion", func(t *testing.T) { haPromotion(t, env, database, pair) })
	t.Run("9b stale read-only primary", func(t *testing.T) { haStalePrimary(t, env, database) })
	t.Run("9c silent database", func(t *testing.T) { haSilentDatabase(t, env, database) })
}

// haPromotion is step 9a. The primary stops while `pulumi up`, `tofu apply`
// and a check of a backup run, and the standby becomes the primary after a
// gap that is longer than the lease. Each command completes or fails with a
// 503. No instance restarts. The check ends succeeded, and the gap does not
// count against its limits.
func haPromotion(t *testing.T, env *e2e.Env, database *e2e.PGPair, pair backupPair) {
	t.Helper()

	const step = "9a promotion"

	ctx := t.Context()
	cluster := env.HA(t)
	ids := haInstanceIDs(cluster)

	backupID := haStartBackup(ctx, t, env)
	haWaitBackupSucceeded(ctx, t, env, backupID, time.Now().Add(haLease+haBackupGrace))

	project := haNewOutageProject(ctx, t, env, pair, haOutageSpec{name: "hafailover", sleep: haWork})

	env.Recorder.SetStep(step)

	before := haStartHeldCheck(ctx, t, env, backupID)
	runs := project.startBoth(ctx, t)

	haWaitForFiles(ctx, t, project.pulumiMarker, project.tofuMarker)

	writesAt := time.Now().Add(haWorkDuration)
	stopped := time.Now()

	database.StopPrimary(ctx, t)
	haWaitReadiness(ctx, t, cluster, http.StatusServiceUnavailable)

	for i := range cluster.Size() {
		haCheckWritesRefused(ctx, t, env, cluster, i)
	}

	haPause(ctx, t, haFailoverGap-time.Since(stopped))
	database.Promote(ctx, t)

	promoted := time.Now()

	t.Logf("the standby is the primary %s after the stop", promoted.Sub(stopped).Round(100*time.Millisecond))
	haFirstWrites(ctx, t, env, stopped, promoted)
	haWaitReadiness(ctx, t, cluster, http.StatusOK)

	if got := haInstanceIDs(cluster); got != ids {
		t.Errorf("the instances read %s after the failover, want the same processes: %s", got, ids)
	}

	<-runs.up.done
	<-runs.apply.done

	haOutageResult(t, env,
		haOutageRun{what: "pulumi up", step: step, tool: e2e.ToolPulumi, run: runs.up, writesAt: writesAt})
	haOutageResult(t, env,
		haOutageRun{what: "tofu apply", step: step, tool: e2e.ToolTofu, run: runs.apply, writesAt: writesAt})

	after := haWaitRestoreOperationEnd(ctx, t, haConnect(ctx, t, env), before.id)
	if after.state != "succeeded" || after.expiries != 0 {
		t.Errorf("the check of the backup reads state %q with %d expiries after the failover, want succeeded with 0",
			after.state, after.expiries)
	}

	haCheckConsistent(ctx, t, env, project)
	haRunAgain(ctx, t, env, project)
}

// haStartHeldCheck starts a check of the backup id, which stages the backup
// and changes nothing else, and holds it in its first step until the primary
// stops. It returns the running operation.
func haStartHeldCheck(ctx context.Context, t *testing.T, env *e2e.Env, id string) haRestoreOperation {
	t.Helper()

	conn := haConnect(ctx, t, env)

	// The stop of the primary ends this transaction, so nothing releases it.
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the check: %v", err)
	}

	if _, lockErr := tx.Exec(ctx, "LOCK TABLE pg_catalog.pg_namespace IN SHARE MODE"); lockErr != nil {
		t.Fatalf("hold the staging of the check: %v", lockErr)
	}

	status, body, err := env.ServerAPIStatus(ctx, http.MethodPost, "/api/dustpan/v1/restores",
		`{"backupID":"`+id+`","checkOnly":true}`)
	if err != nil || status != http.StatusAccepted {
		t.Fatalf("POST restores answers %d: %v (%s)", status, err, body)
	}

	return haWaitRestoreClaim(ctx, t, haConnect(ctx, t, env))
}

// haInstanceIDs returns the instance IDs of every process that ran, so two
// equal values mean that no instance restarted.
func haInstanceIDs(cluster *e2e.HACluster) string {
	ids := make([]string, 0, cluster.Size())

	for i := range cluster.Size() {
		ids = append(ids, strings.Join(cluster.IDs(i), ","))
	}

	return strings.Join(ids, " ")
}

// haPause waits for d, or fails the test when it ends first.
func haPause(ctx context.Context, t *testing.T, d time.Duration) {
	t.Helper()

	select {
	case <-ctx.Done():
		t.Fatalf("the wait ended: %v", ctx.Err())
	case <-time.After(d):
	}
}

// haFirstWrites sends a write to each instance until it succeeds, and logs
// the time of the first success. Until then each answer is a 503.
func haFirstWrites(ctx context.Context, t *testing.T, env *e2e.Env, stopped, promoted time.Time) {
	t.Helper()

	ctx, cancel := context.WithTimeout(ctx, haFirstWrite)
	defer cancel()

	var wg sync.WaitGroup

	for i := range env.HA(t).Size() {
		wg.Go(func() {
			if err := haFirstWriteOf(ctx, env.HA(t), env.TokenA(), i); err != nil {
				t.Errorf("instance %d after the promotion: %v", i, err)

				return
			}

			now := time.Now()
			t.Logf("instance %d: first write %s after the promotion, %s after the stop", i,
				now.Sub(promoted).Round(10*time.Millisecond), now.Sub(stopped).Round(100*time.Millisecond))
		})
	}

	wg.Wait()
}

// errHAWrite is an answer that a write must not get during a failover.
var errHAWrite = errors.New("a write answers neither 503 nor 201")

// haFirstWriteOf sends writes to instance i until one succeeds or ctx ends. It
// returns an error for an answer that is neither 503 nor a success.
func haFirstWriteOf(ctx context.Context, cluster *e2e.HACluster, token string, i int) error {
	for n := 0; ; n++ {
		status, err := haCreateWorkspace(ctx, cluster, token, i, fmt.Sprintf("first-%d-%d", i, n))

		switch {
		case status == http.StatusCreated:
			return nil
		case err == nil && status != http.StatusServiceUnavailable:
			return fmt.Errorf("%w: %d", errHAWrite, status)
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("no write succeeded, the last answer is %d (%w): %w", status, err, ctx.Err())
		case <-time.After(haPollEvery):
		}
	}
}

// haCreateWorkspace creates the workspace name through instance i and returns
// the status of the answer.
func haCreateWorkspace(ctx context.Context, cluster *e2e.HACluster, token string, i int, name string) (int, error) {
	resp, err := cluster.Send(ctx, i, e2e.InstanceRequest{
		Method: http.MethodPost,
		Path:   "/api/v2/organizations/" + e2e.Namespace + "/workspaces",
		Header: http.Header{
			"Authorization": {"Bearer " + token},
			"Content-Type":  {"application/vnd.api+json"},
		},
		Body: `{"data":{"type":"workspaces","attributes":{"name":"` + name + `"}}}`,
	})

	return resp.Status, err
}

// haRunAgain runs both commands again after an outage, with the remedy of the
// guide for an update that stays running, and checks that nothing is left to
// change.
func haRunAgain(ctx context.Context, t *testing.T, env *e2e.Env, project haOutageProject) {
	t.Helper()

	haCancelStuckUpdate(ctx, t, env, project)
	project.pulumi.runWith(ctx, t, []string{"E2E_HA_PULUMI_STARTED=" + project.pulumiMarker},
		"up", "--yes", "--non-interactive", "--stack", project.stack)
	project.tofu.runWith(ctx, t, []string{"E2E_HA_TOFU_STARTED=" + project.tofuMarker},
		"apply", "-input=false", "-auto-approve", "-no-color")
	project.pulumi.run(ctx, t, "preview", "--expect-no-changes", "--non-interactive", "--stack", project.stack)
	project.tofu.run(ctx, t, "plan", "-detailed-exitcode", "-input=false", "-no-color")
}

// haStalePrimary is step 9b. The old primary runs again as a read-only
// server, and the database name of one instance points at it. That instance
// answers 503 and turns unready with the name of the check. The others stay
// ready. When the name points at the primary again, the instance turns ready
// with no restart.
func haStalePrimary(t *testing.T, env *e2e.Env, database *e2e.PGPair) {
	t.Helper()

	const stale = 1

	ctx := t.Context()
	cluster := env.HA(t)
	ids := haInstanceIDs(cluster)

	env.Recorder.SetStep("9b stale read-only primary")
	database.StartOldPrimary(ctx, t)
	haCheckRefusesWrites(ctx, t, database.OldPrimaryURL())

	t.Cleanup(func() { database.PointAtPrimary(t, stale) })
	database.PointAtOldPrimary(t, stale)
	haWaitUnready(ctx, t, cluster, stale, haReadOnlyCheck)
	haCheckWritesRefused(ctx, t, env, cluster, stale)

	for i := range cluster.Size() {
		if i == stale {
			continue
		}

		if status, err := haCreateWorkspace(ctx, cluster, env.TokenA(), i, fmt.Sprintf("stale-%d", i)); err != nil ||
			status != http.StatusCreated {
			t.Errorf("instance %d: a write answers %d (%v) while instance %d is stale, want 201", i, status, err, stale)
		}
	}

	database.PointAtPrimary(t, stale)

	back := time.Now()
	haWaitReadiness(ctx, t, cluster, http.StatusOK)

	took := time.Since(back)
	t.Logf(
		"instance %d ready %s after its database name pointed at the primary",
		stale,
		took.Round(100*time.Millisecond),
	)

	if took > haStaleReady {
		t.Errorf("instance %d needed %s to turn ready, want at most %s", stale, took, haStaleReady)
	}

	if got := haInstanceIDs(cluster); got != ids {
		t.Errorf("the instances read %s, want the same processes: %s", got, ids)
	}
}

// haCheckRefusesWrites fails the test unless the server at url answers and
// refuses writes: without that, the stale step proves nothing.
func haCheckRefusesWrites(ctx context.Context, t *testing.T, url string) {
	t.Helper()

	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("connect to the old primary: %v", err)
	}

	defer func() {
		if err := conn.Close(ctx); err != nil {
			t.Errorf("close the connection to the old primary: %v", err)
		}
	}()

	var recovery bool
	if err := conn.QueryRow(ctx, "SELECT pg_is_in_recovery()").Scan(&recovery); err != nil || !recovery {
		t.Fatalf("the old primary reads recovery %t (%v), want a read-only server", recovery, err)
	}
}

// haWaitUnready waits until instance i answers 503 on /health/ready with the
// failed check name. Another check that needs the database can fail too.
func haWaitUnready(ctx context.Context, t *testing.T, cluster *e2e.HACluster, i int, name string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(ctx, haOutageReady)
	defer cancel()

	for {
		resp, err := cluster.Send(ctx, i,
			e2e.InstanceRequest{Method: http.MethodGet, Path: "/health/ready", Header: nil, Body: ""})
		if err == nil && resp.Status == http.StatusServiceUnavailable {
			var doc struct {
				Failed []string `json:"failed"`
			}

			if decodeErr := json.Unmarshal([]byte(resp.Body), &doc); decodeErr != nil {
				t.Fatalf("instance %d: /health/ready answers %q: %v", i, resp.Body, decodeErr)
			}

			if slices.Contains(doc.Failed, name) {
				return
			}
		}

		select {
		case <-ctx.Done():
			t.Fatalf("instance %d: /health/ready did not name %s (last: %+v, %v)", i, name, resp, err)
		case <-time.After(haPollEvery * 4):
		}
	}
}

// haSilentDatabase is step 9c. The network to the database drops each byte and
// closes no connection. Each instance turns unready, and each request ends
// with a 503 within the deadline of the server and not at the TCP timeout of
// the host. When the bytes flow again, the instances turn ready with no
// restart.
func haSilentDatabase(t *testing.T, env *e2e.Env, database *e2e.PGPair) {
	t.Helper()

	ctx := t.Context()
	cluster := env.HA(t)
	ids := haInstanceIDs(cluster)

	env.Recorder.SetStep("9c silent database")

	database.Hold()
	t.Cleanup(database.Release)

	var wg sync.WaitGroup

	for i := range cluster.Size() {
		wg.Go(func() {
			sent := time.Now()
			status, err := haCreateWorkspace(ctx, cluster, env.TokenA(), i, fmt.Sprintf("silent-%d", i))
			took := time.Since(sent)

			t.Logf("instance %d: a write to a silent database answers %d after %s", i, status,
				took.Round(100*time.Millisecond))

			if err != nil || status != http.StatusServiceUnavailable || took > haHeldAnswer {
				t.Errorf("instance %d: a write answers %d (%v) after %s, want 503 within %s",
					i, status, err, took, haHeldAnswer)
			}
		})
	}

	wg.Wait()
	haWaitReadiness(ctx, t, cluster, http.StatusServiceUnavailable)

	database.Release()

	back := time.Now()
	haWaitReadiness(ctx, t, cluster, http.StatusOK)
	t.Logf("instances ready %s after the database answered again", time.Since(back).Round(100*time.Millisecond))

	for i := range cluster.Size() {
		status, err := haCreateWorkspace(ctx, cluster, env.TokenA(), i, fmt.Sprintf("answers-%d", i))
		if err != nil || status != http.StatusCreated {
			t.Errorf("instance %d: a write answers %d (%v) after the database answered again, want 201", i, status, err)
		}
	}

	if got := haInstanceIDs(cluster); got != ids {
		t.Errorf("the instances read %s, want the same processes: %s", got, ids)
	}
}
