package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
)

// replayQueryCase is one query of the replay, or the read of the journal. shadow
// makes a temporary table of the name of the table of the query, with the same
// columns, and attach makes a table of that name with other columns in the
// database that the test attaches as live.
type replayQueryCase struct {
	name   string
	table  string
	shadow string
	attach string
	run    func(ctx context.Context, q *db.Queries) error
}

// changed returns f as a function that drops the count of changed rows.
func changed(f func(context.Context, *db.Queries) (int64, error)) func(context.Context, *db.Queries) error {
	return func(ctx context.Context, q *db.Queries) error {
		_, err := f(ctx, q)

		return err
	}
}

// replayQueryCases lists every query of the replay and of the journal read.
func replayQueryCases() []replayQueryCase {
	return []replayQueryCase{
		{
			name: "ReplayDisablePrincipal", table: "principals",
			shadow: "CREATE TEMP TABLE principals AS SELECT * FROM main.principals WHERE 0",
			attach: "CREATE TABLE IF NOT EXISTS principals (unrelated INTEGER)",
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayDisablePrincipal(ctx, db.ReplayDisablePrincipalParams{AtMs: 1, Target: "x"})
			}),
		},
		{
			name: "ReplayDisableProvider", table: "sign_in_providers",
			shadow: "CREATE TEMP TABLE sign_in_providers AS SELECT * FROM main.sign_in_providers WHERE 0",
			attach: "CREATE TABLE IF NOT EXISTS sign_in_providers (unrelated INTEGER)",
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayDisableProvider(ctx, db.ReplayDisableProviderParams{AtMs: 1, Target: "x"})
			}),
		},
		{
			name: "ReplayEndProviderSessions", table: "sessions",
			shadow: "CREATE TEMP TABLE sessions AS SELECT * FROM main.sessions WHERE 0",
			attach: "CREATE TABLE IF NOT EXISTS sessions (unrelated INTEGER)",
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayEndProviderSessions(ctx, db.ReplayEndProviderSessionsParams{
					AtMs: 1, EndReason: "x", Target: "x",
				})
			}),
		},
		{
			name: "ReplayEndSession", table: "sessions",
			shadow: "CREATE TEMP TABLE sessions AS SELECT * FROM main.sessions WHERE 0",
			attach: "CREATE TABLE IF NOT EXISTS sessions (unrelated INTEGER)",
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayEndSession(ctx, db.ReplayEndSessionParams{AtMs: 1, EndReason: "x", Target: "x"})
			}),
		},
		{
			name: "ReplayEndTempAdmin", table: "temp_admins",
			shadow: "CREATE TEMP TABLE temp_admins AS SELECT * FROM main.temp_admins WHERE 0",
			attach: "CREATE TABLE IF NOT EXISTS temp_admins (unrelated INTEGER)",
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayEndTempAdmin(ctx, db.ReplayEndTempAdminParams{AtMs: 1, Target: "x"})
			}),
		},
		{
			name: "ReplayReleaseRunnerClaims", table: "durable_operations",
			shadow: "CREATE TEMP TABLE durable_operations AS SELECT * FROM main.durable_operations WHERE 0",
			attach: "CREATE TABLE IF NOT EXISTS durable_operations (unrelated INTEGER)",
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayReleaseRunnerClaims(ctx, "x")
			}),
		},
		{
			name: "ReplayRetireRunner", table: "runners",
			shadow: "CREATE TEMP TABLE runners AS SELECT * FROM main.runners WHERE 0",
			attach: "CREATE TABLE IF NOT EXISTS runners (unrelated INTEGER)",
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayRetireRunner(ctx, db.ReplayRetireRunnerParams{AtMs: 1, Target: "x"})
			}),
		},
		{
			name: "ReplayRevokeGrant", table: "grants",
			shadow: "CREATE TEMP TABLE grants AS SELECT * FROM main.grants WHERE 0",
			attach: "CREATE TABLE IF NOT EXISTS grants (unrelated INTEGER)",
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayRevokeGrant(ctx, db.ReplayRevokeGrantParams{AtMs: 1, RevokedBy: "x", Target: "x"})
			}),
		},
		{
			name: "ReplayRevokeJoinToken", table: "runner_join_tokens",
			shadow: "CREATE TEMP TABLE runner_join_tokens AS SELECT * FROM main.runner_join_tokens WHERE 0",
			attach: "CREATE TABLE IF NOT EXISTS runner_join_tokens (unrelated INTEGER)",
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayRevokeJoinToken(ctx, db.ReplayRevokeJoinTokenParams{AtMs: 1, Target: "x"})
			}),
		},
		{
			name: "ReplayRevokeToken", table: "access_tokens",
			shadow: "CREATE TEMP TABLE access_tokens AS SELECT * FROM main.access_tokens WHERE 0",
			attach: "CREATE TABLE IF NOT EXISTS access_tokens (unrelated INTEGER)",
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayRevokeToken(ctx, db.ReplayRevokeTokenParams{AtMs: 1, Target: "x"})
			}),
		},
		{
			name: "ReplayTempAdminDisablePrincipal", table: "principals",
			shadow: "CREATE TEMP TABLE principals AS SELECT * FROM main.principals WHERE 0",
			attach: "CREATE TABLE IF NOT EXISTS principals (unrelated INTEGER)",
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayTempAdminDisablePrincipal(ctx, db.ReplayTempAdminDisablePrincipalParams{
					AtMs: 1, Target: "x",
				})
			}),
		},
		{
			name: "ReplayTempAdminRemoveMemberships", table: "group_members",
			shadow: "CREATE TEMP TABLE group_members AS SELECT * FROM main.group_members WHERE 0",
			attach: "CREATE TABLE IF NOT EXISTS group_members (unrelated INTEGER)",
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayTempAdminRemoveMemberships(ctx, db.ReplayTempAdminRemoveMembershipsParams{
					AtMs: 1, Target: "x",
				})
			}),
		},
		{
			name: "ReplayTempAdminRevokeGrants", table: "grants",
			shadow: "CREATE TEMP TABLE grants AS SELECT * FROM main.grants WHERE 0",
			attach: "CREATE TABLE IF NOT EXISTS grants (unrelated INTEGER)",
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayTempAdminRevokeGrants(ctx, db.ReplayTempAdminRevokeGrantsParams{
					AtMs: 1, RevokedBy: "x", Target: "x",
				})
			}),
		},
		{
			name: "ReplayTempAdminRevokeTokens", table: "access_tokens",
			shadow: "CREATE TEMP TABLE access_tokens AS SELECT * FROM main.access_tokens WHERE 0",
			attach: "CREATE TABLE IF NOT EXISTS access_tokens (unrelated INTEGER)",
			run: changed(func(ctx context.Context, q *db.Queries) (int64, error) {
				return q.ReplayTempAdminRevokeTokens(ctx, db.ReplayTempAdminRevokeTokensParams{AtMs: 1, Target: "x"})
			}),
		},
		{
			name: "CountEnabledBreakGlassTarget", table: "principals",
			shadow: "CREATE TEMP TABLE principals AS SELECT * FROM main.principals WHERE 0",
			attach: "CREATE TABLE IF NOT EXISTS principals (unrelated INTEGER)",
			run: func(ctx context.Context, q *db.Queries) error {
				_, err := q.CountEnabledBreakGlassTarget(ctx, "x")

				return err
			},
		},
		{
			name: "ReadMaintenanceRevocations", table: "maintenance_revocations",
			shadow: "CREATE TEMP TABLE maintenance_revocations AS SELECT * FROM main.maintenance_revocations WHERE 0",
			attach: "CREATE TABLE IF NOT EXISTS maintenance_revocations (unrelated INTEGER)",
			run: func(ctx context.Context, q *db.Queries) error {
				_, err := q.ReadMaintenanceRevocations(ctx)

				return err
			},
		},
	}
}

// migratedFile migrates a database file in a directory of the test and returns
// its path.
func migratedFile(ctx context.Context, t *testing.T, name string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)

	st, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}

	if err = st.Close(); err != nil {
		t.Fatalf("close %s: %v", path, err)
	}

	return path
}

// openOneConn opens the database file at path with one connection, so that an
// ATTACH and a temporary object stay on the connection of the test.
func openOneConn(t *testing.T, path string) *sql.DB {
	t.Helper()

	conn, err := sql.Open("sqlite3", "file:"+path+"?_pragma=foreign_keys(off)")
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}

	conn.SetMaxOpenConns(1)

	t.Cleanup(func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Logf("close: %v", closeErr)
		}
	})

	return conn
}

// beginReplayTx begins the transaction of a replay on conn. The test rolls it
// back at its end.
func beginReplayTx(ctx context.Context, t *testing.T, conn *sql.DB) *sql.Tx {
	t.Helper()

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	t.Cleanup(func() {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
			t.Logf("rollback: %v", rbErr)
		}
	})

	return tx
}

// TestReplayQueriesResolveInMainWithAnAttachedLiveDatabase sends each query of
// the replay and of the journal read to a connection with a database attached as
// live, where each table of the replay has other columns than the table of
// main. A query that resolved a table in live would fail with a missing column.
// All succeed, so each resolves in main.
func TestReplayQueriesResolveInMainWithAnAttachedLiveDatabase(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	staged := migratedFile(ctx, t, "staged.db")
	liveFile := filepath.Join(t.TempDir(), "live.db")

	other := openOneConn(t, liveFile)
	for _, tc := range replayQueryCases() {
		if _, err := other.ExecContext(ctx, tc.attach); err != nil {
			t.Fatalf("make %s in live: %v", tc.table, err)
		}
	}

	conn := openOneConn(t, staged)
	if _, err := conn.ExecContext(ctx, `ATTACH DATABASE ? AS live`, liveFile); err != nil {
		t.Fatalf("attach live: %v", err)
	}

	q := db.New(conn)

	// The queries share one connection, so they run one after the other.
	for _, tc := range replayQueryCases() {
		if err := tc.run(ctx, q); err != nil {
			t.Errorf("%s with live attached: %v (the query found a table of live)", tc.name, err)
		}
	}
}

// TestReplayRefusesTemporaryShadows sends a temporary table of the name of each
// table of the replay, with the same columns as the table of main, to
// replayRevocations. SQLite would search the temporary schema first and the
// replay would change the shadow, or read an empty journal, and skip each
// revocation in silence. The replay fails closed with errReplayShadow.
func TestReplayRefusesTemporaryShadows(t *testing.T) {
	t.Parallel()

	for _, tc := range replayQueryCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			conn := openOneConn(t, migratedFile(ctx, t, "staged.db"))

			if _, err := conn.ExecContext(ctx, tc.shadow); err != nil {
				t.Fatalf("make the shadow: %v", err)
			}

			tx := beginReplayTx(ctx, t, conn)
			if err := replayRevocations(ctx, tx, ""); !errors.Is(err, errReplayShadow) {
				t.Fatalf("replayRevocations with a temporary %s = %v, want errReplayShadow", tc.table, err)
			}
		})
	}
}

// TestReplayRefusesTemporaryTrigger sends a temporary trigger to the replay:
// the trigger could undo a revocation after the update. It is an object of the
// temporary schema, so the replay refuses it as it refuses a table.
func TestReplayRefusesTemporaryTrigger(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := openOneConn(t, migratedFile(ctx, t, "staged.db"))

	const trigger = `CREATE TEMP TRIGGER undo AFTER UPDATE ON main.sessions BEGIN SELECT 1; END`
	if _, err := conn.ExecContext(ctx, trigger); err != nil {
		t.Fatalf("make the trigger: %v", err)
	}

	tx := beginReplayTx(ctx, t, conn)
	if err := replayRevocations(ctx, tx, ""); !errors.Is(err, errReplayShadow) {
		t.Fatalf("replayRevocations with a temporary trigger = %v, want errReplayShadow", err)
	}
}
