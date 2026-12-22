//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/e2e"
)

// haRestoreOperation is the newest restore operation that the database holds.
type haRestoreOperation struct {
	id       string
	state    string
	owner    string
	expiries int64
}

// haReadRestoreOperation reads the newest restore operation of the database.
func haReadRestoreOperation(ctx context.Context, t *testing.T, conn *pgx.Conn) (haRestoreOperation, bool) {
	t.Helper()

	var op haRestoreOperation

	rows, err := conn.Query(ctx,
		`SELECT id, state, COALESCE(claim_owner, ''), expiries FROM durable_operations `+
			`WHERE kind = 'restore' ORDER BY created_at_ms DESC LIMIT 1`)
	if err != nil {
		t.Fatalf("read the restore operation: %v", err)
	}

	defer rows.Close()

	if !rows.Next() {
		return op, false
	}

	if err := rows.Scan(&op.id, &op.state, &op.owner, &op.expiries); err != nil {
		t.Fatalf("scan the restore operation: %v", err)
	}

	return op, true
}

// haWaitRestoreClaim waits until a worker holds the claim of the newest
// restore operation, and returns the operation.
func haWaitRestoreClaim(ctx context.Context, t *testing.T, conn *pgx.Conn) haRestoreOperation {
	t.Helper()

	ctx, cancel := context.WithTimeout(ctx, haLease+haBackupGrace)
	defer cancel()

	for {
		if op, ok := haReadRestoreOperation(ctx, t, conn); ok && op.state == "running" && op.owner != "" {
			return op
		}

		select {
		case <-ctx.Done():
			t.Fatalf("no worker claimed the restore: %v", ctx.Err())
		case <-time.After(haPollEvery):
		}
	}
}

// haStartRestore starts a restore of the backup id through the installation
// API and returns the restore ID.
func haStartRestore(ctx context.Context, t *testing.T, env *e2e.Env, id string) string {
	t.Helper()

	status, body, err := env.ServerAPIStatus(ctx, http.MethodPost, "/api/dustpan/v1/restores", `{"backupID":"`+id+`"}`)
	if err != nil || status != http.StatusAccepted {
		t.Fatalf("POST restores answers %d: %v (%s)", status, err, body)
	}

	var started restoreStartDoc

	if err := json.Unmarshal([]byte(body), &started); err != nil || started.ID == "" {
		t.Fatalf("POST restores answers %q, want an id: %v", body, err)
	}

	return started.ID
}

// haWaitRestoreSucceeded polls the restore id until it is succeeded, and
// fails the test when it fails or when the deadline passes. Any instance
// answers the state.
func haWaitRestoreSucceeded(ctx context.Context, t *testing.T, env *e2e.Env, id string, deadline time.Time) {
	t.Helper()

	for time.Now().Before(deadline) {
		status, body, err := env.ServerAPIStatus(ctx, http.MethodGet, "/api/dustpan/v1/restores/"+id, "")
		if err == nil && status == http.StatusOK {
			var doc restoreStateDoc

			if err := json.Unmarshal([]byte(body), &doc); err != nil {
				t.Fatalf("decode restore %s %q: %v", id, body, err)
			}

			haCheckRestoreCleanup(t, id, doc.Cleanup)

			switch doc.State {
			case "succeeded":
				return
			case "checking", "applying":
			default:
				t.Fatalf("restore %s reads %q with the error %q, want succeeded", id, doc.State, doc.Error)
			}
		}

		select {
		case <-ctx.Done():
			t.Fatalf("wait for restore %s: %v", id, ctx.Err())
		case <-time.After(haPollEvery):
		}
	}

	t.Fatalf("restore %s did not end succeeded within the lease period (%s) and %s",
		id, haLease, haBackupGrace)
}

// haCheckRestoreCleanup fails the test unless the cleanup waits of the
// restore id show with their effective limit, and a wait shows its reason.
func haCheckRestoreCleanup(t *testing.T, id string, cleanup restoreCleanupDoc) {
	t.Helper()

	if cleanup.Limit != 10 || cleanup.Deferrals < 0 || cleanup.Deferrals > cleanup.Limit ||
		(cleanup.Deferrals == 0) != (cleanup.LastWait == "") {
		t.Fatalf("restore %s cleanup reads %+v, want at most 10 waits, each with its reason", id, cleanup)
	}
}

// haWaitRestoreOperationEnd waits until the durable operation id has ended.
func haWaitRestoreOperationEnd(ctx context.Context, t *testing.T, conn *pgx.Conn, id string) haRestoreOperation {
	t.Helper()

	ctx, cancel := context.WithTimeout(ctx, haOperationEnd)
	defer cancel()

	for {
		op, ok := haReadRestoreOperation(ctx, t, conn)
		if !ok || op.id != id {
			t.Fatalf("the newest restore operation is %+v, want operation %s", op, id)
		}

		if op.state != "running" && op.state != "pending" {
			return op
		}

		select {
		case <-ctx.Done():
			t.Fatalf("the restore operation %s stays %s: %v", id, op.state, ctx.Err())
		case <-time.After(haPollEvery):
		}
	}
}

// haRestoreWork are the CLI projects whose state the restore step reads back.
type haRestoreWork struct {
	pulumi, tofu haCLI
	stack        string
	host         string
}

// The outputs of the projects of the restore step: the value in the backup,
// and the value that a later run writes over it.
const (
	haRestoreInBackup    = "in-the-backup"
	haRestoreAfterBackup = "after-the-backup"
)

// haRestorePulumiProgram returns the Pulumi project of the restore step. It
// has no resource, so each run writes only the output value. A preview does
// not count a changed output as a change, so the step compares the output.
func haRestorePulumiProgram(value string) string {
	return `name: harestore
runtime: yaml
outputs:
  value: ` + value + `
`
}

// haRestoreTofuConfig returns the OpenTofu configuration of the restore step.
func haRestoreTofuConfig(host, value string) string {
	return `terraform {
  cloud {
    hostname     = ` + strconv.Quote(host) + `
    organization = ` + strconv.Quote(e2e.Namespace) + `
    workspaces {
      name = "harestore"
    }
  }
}

output "value" {
  value = ` + strconv.Quote(value) + `
}
`
}

// haNewRestoreWork prepares the stack and the workspace of the restore step.
func haNewRestoreWork(ctx context.Context, t *testing.T, env *e2e.Env, pair backupPair) haRestoreWork {
	t.Helper()

	w := haRestoreWork{
		pulumi: haCLI{env: env, install: pair.pulumi, dir: t.TempDir()},
		tofu:   haCLI{env: env, install: pair.tofu, dir: t.TempDir()},
		stack:  e2e.Namespace + "/harestore/dev",
		host:   env.Host(),
	}

	w.setProjects(t, haRestoreInBackup)
	w.pulumi.run(ctx, t, "stack", "init", w.stack)
	w.tofu.run(ctx, t, "init", "-input=false", "-no-color")

	return w
}

// setProjects writes both projects with the output value.
func (w haRestoreWork) setProjects(t *testing.T, value string) {
	t.Helper()

	haWriteFile(t, filepath.Join(w.pulumi.dir, "Pulumi.yaml"), haRestorePulumiProgram(value))
	haWriteFile(t, filepath.Join(w.tofu.dir, "main.tf"), haRestoreTofuConfig(w.host, value))
}

// apply writes the output value to the state of both tools.
func (w haRestoreWork) apply(ctx context.Context, t *testing.T, value string) {
	t.Helper()

	w.setProjects(t, value)
	w.pulumi.run(ctx, t, "up", "--yes", "--non-interactive", "--stack", w.stack)
	w.tofu.run(ctx, t, "apply", "-input=false", "-auto-approve", "-no-color")
}

// checkRestored fails the test unless both CLIs read the value of the backup,
// a preview of the project of the backup succeeds, and a plan of the OpenTofu
// project of the backup shows no changes.
func (w haRestoreWork) checkRestored(ctx context.Context, t *testing.T) {
	t.Helper()

	up := w.pulumi.run(ctx, t, "stack", "output", "value", "--stack", w.stack)
	if got := strings.TrimSpace(up.Stdout); got != haRestoreInBackup {
		t.Errorf("pulumi stack output reads %q after the restore, want %q", got, haRestoreInBackup)
	}

	tofu := w.tofu.run(ctx, t, "output", "-raw", "-no-color", "value")
	if got := strings.TrimSpace(tofu.Stdout); got != haRestoreInBackup {
		t.Errorf("tofu output reads %q after the restore, want %q", got, haRestoreInBackup)
	}

	w.setProjects(t, haRestoreInBackup)
	w.pulumi.run(ctx, t, "preview", "--expect-no-changes", "--non-interactive", "--stack", w.stack)
	w.tofu.run(ctx, t, "plan", "-detailed-exitcode", "-input=false", "-no-color")
}

// haRestartDuringRestore is step 4. It takes a backup, writes newer state over
// it and runs two restores of the backup:
//
//   - During the first restore it restarts each instance that does not hold the
//     claim, one after another. The restore must end succeeded with no
//     expiry, and each restart must leave the claim with its holder.
//   - During the second restore it sends SIGKILL to the holder. The restore
//     must end succeeded on another instance within the lease period plus 60 s,
//     with one expiry and no operator action.
//
// After each restore both CLIs must read the state of the backup.
func haRestartDuringRestore(t *testing.T, env *e2e.Env, pair backupPair) {
	t.Helper()

	ctx := t.Context()
	cluster := env.HA(t)

	env.Recorder.SetStep("4 restart during restore")

	work := haNewRestoreWork(ctx, t, env, pair)
	work.apply(ctx, t, haRestoreInBackup)

	backupID := haStartBackup(ctx, t, env)
	haWaitBackupSucceeded(ctx, t, env, backupID, time.Now().Add(haLease+haBackupGrace))

	work.apply(ctx, t, haRestoreAfterBackup)

	conn := haConnect(ctx, t, env)

	haRestoreWithRestarts(ctx, t, env, conn, backupID)
	work.checkRestored(ctx, t)

	work.apply(ctx, t, haRestoreAfterBackup)

	haRestoreWithKill(ctx, t, env, conn, backupID)
	work.checkRestored(ctx, t)

	if err := cluster.WaitHealthy(ctx); err != nil {
		t.Fatalf("%v", err)
	}
}

// haHoldStaging opens a transaction that stops each statement that adds,
// renames or drops a schema in the test database, or changes its grants. The
// first step of a restore creates a schema for the staged data, so the restore
// stays in that step until release runs, however small the backup is. The lock
// needs a superuser. The pairs share the database, so the restore of another
// pair can also wait for that time: in its staging, its swap or its cleanup.
// Reads and writes of rows do not wait.
func haHoldStaging(ctx context.Context, t *testing.T, env *e2e.Env) func() {
	t.Helper()

	tx, err := haConnect(ctx, t, env).Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the staging: %v", err)
	}

	if _, err := tx.Exec(ctx, "LOCK TABLE pg_catalog.pg_namespace IN SHARE MODE"); err != nil {
		t.Fatalf("hold the staging of a restore: %v", err)
	}

	var once sync.Once

	release := func() {
		once.Do(func() {
			if err := tx.Rollback(context.WithoutCancel(ctx)); err != nil {
				t.Errorf("end the transaction that holds the staging: %v", err)
			}
		})
	}
	t.Cleanup(release)

	return release
}

// haRestartInstance stops instance i with SIGTERM, fails the test unless it
// exits with status 0, and starts it again.
func haRestartInstance(ctx context.Context, t *testing.T, cluster *e2e.HACluster, i int) {
	t.Helper()

	if err := cluster.Stop(i); err != nil {
		t.Fatalf("stop instance %d: %v", i, err)
	}

	if exit := cluster.LastExit(i); exit != nil {
		t.Fatalf("instance %d did not exit with status 0 on SIGTERM: %v\n%s", i, exit, cluster.Logs(i))
	}

	if err := cluster.Start(ctx, i); err != nil {
		t.Fatalf("start instance %d again: %v", i, err)
	}
}

// haRestoreWithRestarts starts a restore and restarts each instance that does
// not hold its claim, one after another, while the restore runs.
func haRestoreWithRestarts(
	ctx context.Context, t *testing.T, env *e2e.Env, conn *pgx.Conn, backupID string,
) {
	t.Helper()

	cluster := env.HA(t)
	release := haHoldStaging(ctx, t, env)
	id := haStartRestore(ctx, t, env, backupID)
	op := haWaitRestoreClaim(ctx, t, conn)

	holder := cluster.IndexOfID(op.owner)
	if holder < 0 {
		t.Fatalf("the claim owner %q is no instance of the cluster", op.owner)
	}

	for i := range cluster.Size() {
		if i == holder {
			continue
		}

		t.Logf("restore %s: instance %d holds the claim, restart instance %d", id, holder, i)
		haRestartOnCleanup(ctx, t, cluster, i)

		haRestartInstance(ctx, t, cluster, i)

		// The restart proves something only while the restore still runs, and a
		// start must not take or fail the restore of another instance.
		now, ok := haReadRestoreOperation(ctx, t, conn)
		if !ok || now.id != op.id || now.state != "running" || now.owner != op.owner {
			t.Fatalf("after the restart of instance %d the restore operation reads %+v, want %+v", i, now, op)
		}
	}

	release()
	haWaitRestoreSucceeded(ctx, t, env, id, time.Now().Add(haLease+haBackupGrace))

	after := haWaitRestoreOperationEnd(ctx, t, conn, op.id)
	if after.state != "succeeded" || after.expiries != 0 {
		t.Fatalf("the restore operation reads state %q with %d expiries, want succeeded with 0",
			after.state, after.expiries)
	}
}

// haRestoreWithKill starts a restore and sends SIGKILL to the instance that
// holds its claim.
func haRestoreWithKill(ctx context.Context, t *testing.T, env *e2e.Env, conn *pgx.Conn, backupID string) {
	t.Helper()

	cluster := env.HA(t)
	release := haHoldStaging(ctx, t, env)
	id := haStartRestore(ctx, t, env, backupID)
	op := haWaitRestoreClaim(ctx, t, conn)

	victim := cluster.IndexOfID(op.owner)
	if victim < 0 {
		t.Fatalf("the claim owner %q is no instance of the cluster", op.owner)
	}

	t.Logf("restore %s, operation %s: instance %d holds the claim", id, op.id, victim)
	haRestartOnCleanup(ctx, t, cluster, victim)

	killed := time.Now()
	if err := cluster.Kill(victim); err != nil {
		t.Fatalf("kill instance %d: %v", victim, err)
	}

	release()
	haWaitRestoreSucceeded(ctx, t, env, id, killed.Add(haLease+haBackupGrace))
	t.Logf("restore %s ended succeeded %s after the kill", id, time.Since(killed).Round(time.Millisecond))

	after := haWaitRestoreOperationEnd(ctx, t, conn, op.id)
	if after.state != "succeeded" || after.expiries != 1 {
		t.Fatalf("the restore operation reads state %q with %d expiries, want succeeded with 1",
			after.state, after.expiries)
	}

	if err := cluster.Start(ctx, victim); err != nil {
		t.Fatalf("start instance %d again: %v", victim, err)
	}
}
