//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/e2e"
)

const (
	// dropWaitLimit bounds the wait for the first cleanup try that a lock on the
	// old data stops: the lock timeout of a try is 5 s.
	dropWaitLimit = time.Minute
	// dropPollEvery is the time between two polls of the server.
	dropPollEvery = 250 * time.Millisecond
	// sinkLagAge is the age that the test gives to the waiting audit entries:
	// more than the limit of 300 s.
	sinkLagAge = 10 * time.Minute
	// sinkLagRecovery bounds the time to turn ready after the sink caught up:
	// the 30 s that readiness holds, with a margin.
	sinkLagRecovery = 2 * time.Minute
)

// TestRestoreDropWaits proves that a lock on the old data does not fail a
// restore. The restore stays in "applying" and shows the wait in the API, the
// swap stays, and the restore ends when the lock goes away.
func TestRestoreDropWaits(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	env := newPostgresEnv(ctx, t)

	if env.InProcess() {
		t.Skip("needs E2E_SERVER=binary: the restore worker runs in the server binary")
	}

	backupID := runBackupCommand(ctx, t, env)

	// The restore must take this stack away, so its absence shows the swap.
	stack := "/api/stacks/" + e2e.Namespace + "/" + e2e.Project
	expectStatus(ctx, t, env, apiCall{http.MethodPost, stack, `{"stackName":"after-the-backup"}`}, http.StatusOK)

	release := holdLiveTable(ctx, t, env.DatabaseURL(t))
	id := startRestoreAs(ctx, t, env, env.TokenA(), backupID)
	doc := waitRestoreCleanupWait(ctx, t, env, id)

	if doc.State != "applying" || doc.Error != "" {
		t.Errorf("restore %s reads state %q with the error %q while a lock holds the old data, want applying",
			id, doc.State, doc.Error)
	}

	if doc.Cleanup.Limit != 10 {
		t.Errorf("restore %s shows the limit %d of cleanup waits, want 10", id, doc.Cleanup.Limit)
	}

	expectStatus(ctx, t, env, apiCall{http.MethodGet, stack + "/after-the-backup", ""}, http.StatusNotFound)

	// The name of the schema of the old data derives from the restore ID.
	old := "restore_prev_" + strings.TrimPrefix(id, "rst-")
	if !schemaExists(ctx, t, env.DatabaseURL(t), old) {
		t.Errorf("schema %s of the old data does not exist while its drop waits", old)
	}

	release()
	waitRestoreSucceeded(ctx, t, env, id)

	if schemaExists(ctx, t, env.DatabaseURL(t), old) {
		t.Errorf("schema %s of the old data still exists after the restore", old)
	}

	expectStatus(ctx, t, env, apiCall{http.MethodGet, stack + "/after-the-backup", ""}, http.StatusNotFound)

	// The command of the guide drops an old schema that stayed.
	leaveOldSchema(ctx, t, env.DatabaseURL(t), old)
	execDatabase(ctx, t, env.DatabaseURL(t), "DROP SCHEMA "+pgx.Identifier{old}.Sanitize()+" CASCADE")

	// An old schema that stays harms no start of the server and no later
	// restore, and that restore drops it.
	leaveOldSchema(ctx, t, env.DatabaseURL(t), old)
	env.StopServer(ctx, t)
	env.StartServer(ctx, t)
	waitRestoreSucceeded(ctx, t, env, startRestoreAs(ctx, t, env, env.TokenA(), backupID))

	if schemaExists(ctx, t, env.DatabaseURL(t), old) {
		t.Errorf("schema %s of the old data still exists after a later restore", old)
	}
}

// leaveOldSchema makes the schema name with a copy of each live table and its
// rows, as a restore leaves it when its cleanup reached the limit of waits.
func leaveOldSchema(ctx context.Context, t *testing.T, database, name string) {
	t.Helper()

	execDatabase(ctx, t, database, "CREATE SCHEMA "+pgx.Identifier{name}.Sanitize())
	execDatabase(ctx, t, database, `DO $$
DECLARE live record;
BEGIN
	FOR live IN SELECT tablename FROM pg_tables WHERE schemaname = current_schema() LOOP
		EXECUTE format('CREATE TABLE '||'`+name+`'||'.%I (LIKE %I INCLUDING ALL)', live.tablename, live.tablename);
		EXECUTE format('INSERT INTO '||'`+name+`'||'.%I OVERRIDING SYSTEM VALUE SELECT * FROM %I', live.tablename, live.tablename);
	END LOOP;
END $$`)
}

// execDatabase runs one statement on the database as an operator does.
func execDatabase(ctx context.Context, t *testing.T, database, statement string) {
	t.Helper()

	conn, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatalf("connect to the database: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(ctx); closeErr != nil {
			t.Errorf("close the database connection: %v", closeErr)
		}
	}()

	if _, execErr := conn.Exec(ctx, statement); execErr != nil {
		t.Fatalf("run %q: %v", statement, execErr)
	}
}

// apiCall is one request to the API.
type apiCall struct {
	method, path, body string
}

// expectStatus sends one request and fails the test unless it answers want.
func expectStatus(ctx context.Context, t *testing.T, env *e2e.Env, call apiCall, want int) {
	t.Helper()

	status, answer, err := env.APIStatus(ctx, call.method, call.path, call.body)
	if err != nil || status != want {
		t.Fatalf("%s %s answers %d %v %s, want %d", call.method, call.path, status, err, answer, want)
	}
}

// schemaExists tells whether the database holds the schema name.
func schemaExists(ctx context.Context, t *testing.T, database, name string) bool {
	t.Helper()

	conn, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatalf("connect to the database: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(ctx); closeErr != nil {
			t.Errorf("close the database connection: %v", closeErr)
		}
	}()

	var exists bool

	row := conn.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_namespace WHERE nspname = $1)", name)
	if scanErr := row.Scan(&exists); scanErr != nil {
		t.Fatalf("read schema %s: %v", name, scanErr)
	}

	return exists
}

// newPostgresEnv returns an environment on PostgreSQL with no CLI, and skips
// the test when the run has no PostgreSQL.
func newPostgresEnv(ctx context.Context, t *testing.T) *e2e.Env {
	t.Helper()

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	if !slices.Contains(databases, e2e.StorePostgres) {
		t.Skip("needs PostgreSQL: SQLite drops no schema and runs one instance")
	}

	if e2e.PostgresURL() == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
	}

	return e2e.NewEnv(ctx, t, e2e.NoCLI(), e2e.StorePostgres)
}

// holdLiveTable reads a live table in an open transaction, as a long query of
// an operator does. The restore can rename the schema of the table, and cannot
// drop it until release runs.
func holdLiveTable(ctx context.Context, t *testing.T, database string) func() {
	t.Helper()

	conn, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatalf("connect to the database: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(context.WithoutCancel(ctx)); closeErr != nil {
			t.Errorf("close the database connection: %v", closeErr)
		}
	})

	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read: %v", err)
	}

	if _, lockErr := tx.Exec(ctx, "LOCK TABLE workspaces IN ACCESS SHARE MODE"); lockErr != nil {
		t.Fatalf("hold the live table: %v", lockErr)
	}

	return func() {
		if rollbackErr := tx.Rollback(ctx); rollbackErr != nil {
			t.Fatalf("end the read: %v", rollbackErr)
		}
	}
}

// waitRestoreCleanupWait polls the restore id until its cleanup shows a wait,
// and returns the answer.
func waitRestoreCleanupWait(ctx context.Context, t *testing.T, env *e2e.Env, id string) restoreStateDoc {
	t.Helper()

	ctx, cancel := context.WithTimeout(ctx, dropWaitLimit)
	defer cancel()

	// The server is another process, so the test polls it and has no clock to
	// inject.
	tick := time.NewTicker(dropPollEvery)
	defer tick.Stop()

	for {
		status, body, err := env.ServerAPIStatus(ctx, http.MethodGet, "/api/dustpan/v1/restores/"+id, "")

		var doc restoreStateDoc
		if err == nil && status == http.StatusOK {
			if decodeErr := json.Unmarshal([]byte(body), &doc); decodeErr != nil {
				t.Fatalf("decode restore %s %q: %v", id, body, decodeErr)
			}
		}

		if doc.Cleanup.Deferrals > 0 && doc.Cleanup.LastWait != "" {
			return doc
		}

		if doc.State == "succeeded" || doc.State == "failed" {
			t.Fatalf("restore %s reads %q with no cleanup wait, want a wait: %s", id, doc.State, body)
		}

		select {
		case <-ctx.Done():
			t.Fatalf("restore %s shows no cleanup wait (last: %d %v %s)", id, status, err, body)
		case <-tick.C:
		}
	}
}

// TestReadinessNamesSinkLag proves the readiness reason of a sink that falls
// behind. A server with only the api component ships no entry, so entries
// that are older than the limit turn it unready with "sink-lag". A server with
// a worker ships them and turns ready.
func TestReadinessNamesSinkLag(t *testing.T) {
	t.Parallel()

	if !e2e.UseBinaryServer() {
		t.Skip("needs E2E_SERVER=binary: the audit sink flag belongs to the server binary")
	}

	ctx := t.Context()

	env := newPostgresEnv(ctx, t)
	if env.HAEnabled() {
		t.Skip("needs one server: the step stops the only worker")
	}

	env.StopServer(ctx, t)
	env.SetAuditSinks(t, e2e.AuditSinkSettings{
		Items: []string{"archive=file:" + filepath.Join(t.TempDir(), "audit.jsonl")},
		Env:   nil,
	})
	env.SetComponents("api")
	env.StartServer(ctx, t)
	// The entries wait, but they are young, so the instance stays ready.
	expectStatus(ctx, t, env, apiCall{http.MethodGet, healthReadyPath, ""}, http.StatusOK)

	ageAuditEntries(ctx, t, env.DatabaseURL(t), sinkLagAge)
	waitReadiness(ctx, t, env, http.StatusServiceUnavailable, "sink-lag")

	env.StopServer(ctx, t)
	env.SetComponents("")
	env.StartServer(ctx, t)
	waitReadiness(ctx, t, env, http.StatusOK)
}

// ageAuditEntries moves the time of each audit entry back by age.
func ageAuditEntries(ctx context.Context, t *testing.T, database string, age time.Duration) {
	t.Helper()

	conn, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatalf("connect to the database: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(ctx); closeErr != nil {
			t.Errorf("close the database connection: %v", closeErr)
		}
	}()

	tag, err := conn.Exec(ctx, "UPDATE audit_entries SET at_ms = at_ms - $1", age.Milliseconds())
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("age the audit entries: %d rows, %v", tag.RowsAffected(), err)
	}
}

// waitReadiness polls the readiness probe until it answers want with exactly
// the failed checks failed, for at most sinkLagRecovery.
func waitReadiness(ctx context.Context, t *testing.T, env *e2e.Env, want int, failed ...string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(ctx, sinkLagRecovery)
	defer cancel()

	tick := time.NewTicker(dropPollEvery)
	defer tick.Stop()

	for {
		status, body, err := env.APIStatus(ctx, http.MethodGet, healthReadyPath, "")

		var doc struct {
			Failed []string `json:"failed"`
		}

		if err == nil {
			err = json.Unmarshal([]byte(body), &doc)
		}

		if err == nil && status == want && slices.Equal(doc.Failed, failed) {
			return
		}

		select {
		case <-ctx.Done():
			t.Fatalf("GET %s does not answer %d with failed %v within %s (last: %d %v %s)",
				healthReadyPath, want, failed, sinkLagRecovery, status, err, body)
		case <-tick.C:
		}
	}
}
