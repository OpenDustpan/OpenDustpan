package sqlite

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
)

// The replay of a revocation runs in the connection of a restore, where the
// live database is attached as "live" beside the staged file ("main"). The
// replay queries name no schema, so SQLite resolves each table in main first.
// This test sends the replay to a connection with "live" attached, where both
// databases hold the same provider row, and proves that only the staged row
// changes.
func TestReplayChangesTheStagedFileNotTheAttachedLiveDatabase(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	dir := t.TempDir()
	staged := filepath.Join(dir, "staged.db")
	live := filepath.Join(dir, "live.db")

	for _, path := range []string{staged, live} {
		seedProvider(ctx, t, path)
	}

	conn, err := sql.Open("sqlite3", "file:"+staged+"?_pragma=foreign_keys(off)")
	if err != nil {
		t.Fatalf("open staged file: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Logf("close: %v", closeErr)
		}
	})

	// One connection: ATTACH holds for that connection only.
	conn.SetMaxOpenConns(1)

	if _, execErr := conn.ExecContext(ctx, `ATTACH DATABASE ? AS live`, live); execErr != nil {
		t.Fatalf("attach live: %v", execErr)
	}

	n, err := db.New(conn).ReplayDisableProvider(ctx, db.ReplayDisableProviderParams{AtMs: 5, Target: "idp"})
	if err != nil {
		t.Fatalf("replay: %v", err)
	}

	if n != 1 {
		t.Fatalf("replay changed %d rows, want 1", n)
	}

	for schema, tc := range map[string]struct {
		query string
		want  int64
	}{
		"main": {query: `SELECT enabled FROM main.sign_in_providers WHERE provider_id = 'idp'`, want: 0},
		"live": {query: `SELECT enabled FROM live.sign_in_providers WHERE provider_id = 'idp'`, want: 1},
	} {
		var enabled int64

		if scanErr := conn.QueryRowContext(ctx, tc.query).Scan(&enabled); scanErr != nil {
			t.Fatalf("read %s: %v", schema, scanErr)
		}

		if enabled != tc.want {
			t.Errorf("%s provider enabled = %d, want %d", schema, enabled, tc.want)
		}
	}
}

// seedProvider migrates the database file at path and adds one enabled
// provider with the ID idp.
func seedProvider(ctx context.Context, t *testing.T, path string) {
	t.Helper()

	st, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}

	_, err = st.conn.ExecContext(ctx, `INSERT INTO sign_in_providers
(provider_id, issuer, display_name, client_id, client_secret, scopes, auto_create, enabled,
 created_at_ms, updated_at_ms, version) VALUES ('idp', 'https://idp.example', 'idp', 'c', x'00', 'openid', 0, 1, 1, 1, 1)`)
	if err != nil {
		t.Fatalf("insert provider: %v", err)
	}

	if err := st.Close(); err != nil {
		t.Fatalf("close %s: %v", path, err)
	}
}
