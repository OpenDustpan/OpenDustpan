//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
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
	backupID := runBackupCommand(ctx, t, env)

	release := holdLiveTable(ctx, t, env.DatabaseURL(t))
	id := startRestoreAs(ctx, t, env, env.TokenA(), backupID)
	doc := waitRestoreCleanupWait(ctx, t, env, id)

	if doc.State != "applying" || doc.Error != "" {
		t.Errorf("restore %s reads state %q with the error %q while a lock holds the old data, want applying",
			id, doc.State, doc.Error)
	}

	release()
	waitRestoreSucceeded(ctx, t, env, id)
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
	ageAuditEntries(ctx, t, env.DatabaseURL(t), sinkLagAge)
	env.StartServer(ctx, t)

	status, body, err := env.APIStatus(ctx, http.MethodGet, healthReadyPath, "")
	if err != nil {
		t.Fatalf("GET %s: %v", healthReadyPath, err)
	}

	var doc struct {
		Failed []string `json:"failed"`
	}

	if decodeErr := json.Unmarshal([]byte(body), &doc); decodeErr != nil {
		t.Fatalf("decode the readiness answer %q: %v", body, decodeErr)
	}

	if status != http.StatusServiceUnavailable || !slices.Equal(doc.Failed, []string{"sink-lag"}) {
		t.Fatalf("GET %s answers %d %s with entries that wait %s, want 503 and failed [sink-lag]",
			healthReadyPath, status, body, sinkLagAge)
	}

	env.StopServer(ctx, t)
	env.SetComponents("")
	env.StartServer(ctx, t)
	waitSinkCaughtUp(ctx, t, env, sinkLagRecovery)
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

// waitSinkCaughtUp polls the readiness probe until it answers 200, for at most limit.
func waitSinkCaughtUp(ctx context.Context, t *testing.T, env *e2e.Env, limit time.Duration) {
	t.Helper()

	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	// The server is another process, so the test polls it and has no clock to
	// inject.
	tick := time.NewTicker(dropPollEvery)
	defer tick.Stop()

	for {
		status, body, err := env.APIStatus(ctx, http.MethodGet, healthReadyPath, "")
		if err == nil && status == http.StatusOK {
			return
		}

		select {
		case <-ctx.Done():
			t.Fatalf("GET %s does not answer 200 within %s (last: %d %v %s)", healthReadyPath, limit, status, err, body)
		case <-tick.C:
		}
	}
}
