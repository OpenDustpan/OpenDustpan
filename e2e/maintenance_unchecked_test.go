//go:build e2e

package e2e_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/e2e"
)

const (
	// uncheckedRestoreID is the restore that the step plants.
	uncheckedRestoreID = "rst-uncheckedaaaaaaaaaaa"
	// uncheckedRestoreCode is the error code of its maintenance answer.
	uncheckedRestoreCode = "restore.data-unchecked"
)

// checkUncheckedRestore proves the way out of a restore whose live data did
// not pass its checks, in an installation that is in maintenance mode: the
// maintenance answer names the restore and the code, the health probes and a
// caller with no credential do not learn it, and the leave writes an audit
// entry that names the restore.
func checkUncheckedRestore(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	plantUncheckedRestore(ctx, t, env)

	status, body, err := env.ServerAPIStatus(ctx, http.MethodGet, "/api/dustpan/v1/maintenance", "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("GET maintenance answers %d %s, error %v, want 200", status, body, err)
	}

	var doc struct {
		UncheckedRestore struct {
			ID      string `json:"id"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"uncheckedRestore"`
	}

	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("decode maintenance %q: %v", body, err)
	}

	got := doc.UncheckedRestore
	if got.ID != uncheckedRestoreID || got.Code != uncheckedRestoreCode || got.Message == "" ||
		strings.Contains(body, "planted") {
		t.Fatalf("GET maintenance answers %s, want the restore with its code and no stored error", body)
	}

	for _, path := range []string{"/health/live", "/health/ready", "/api/dustpan/v1/maintenance"} {
		_, body, err := env.ServerAPIStatusBare(ctx, http.MethodGet, path)
		if err != nil {
			t.Fatalf("GET %s with no credential: %v", path, err)
		}

		if strings.Contains(body, uncheckedRestoreID) || strings.Contains(body, uncheckedRestoreCode) {
			t.Fatalf("GET %s with no credential names the restore: %s", path, body)
		}
	}

	leaveMaintenance(ctx, t, env)

	status, body, err = env.ServerAPIStatus(ctx, http.MethodGet, "/api/audit/entries?organization=@server", "")
	if err != nil || status != http.StatusOK || !strings.Contains(body, "restore "+uncheckedRestoreID+" failed") {
		t.Fatalf("GET audit answers %d, error %v, want the leave entry of %s: %s", status, err, uncheckedRestoreID, body)
	}
}

// plantUncheckedRestore writes a failed restore with unchecked live data to the
// database of the server. No API route makes the check of the restored data
// fail.
func plantUncheckedRestore(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	const columns = `INSERT INTO restores (id, state, backup_id, started_at_ms, ended_at_ms, error, data_unchecked)
VALUES ('` + uncheckedRestoreID + `', 'failed', 'bkp-unchecked00000001', 1, 2, 'planted check', `

	dsn := env.DatabaseURL(t)

	file, ok := strings.CutPrefix(dsn, "sqlite:")
	if !ok {
		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatalf("connect to the database: %v", err)
		}

		defer func() {
			if closeErr := conn.Close(context.WithoutCancel(ctx)); closeErr != nil {
				t.Errorf("close the database: %v", closeErr)
			}
		}()

		// The store keeps the restores in its control schema.
		const path = `SELECT set_config('search_path', current_schema() || '_control', false)`
		if _, err := conn.Exec(ctx, path); err != nil {
			t.Fatalf("select the control schema: %v", err)
		}

		if _, err := conn.Exec(ctx, columns+"TRUE)"); err != nil {
			t.Fatalf("plant the restore: %v", err)
		}

		return
	}

	query := url.Values{}
	query.Add("_pragma", "busy_timeout(10000)")

	conn, err := sql.Open("sqlite3", (&url.URL{Scheme: "file", Path: file, RawQuery: query.Encode()}).String())
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close the database: %v", closeErr)
		}
	}()

	if _, err := conn.ExecContext(ctx, columns+"1)"); err != nil {
		t.Fatalf("plant the restore: %v", err)
	}
}
