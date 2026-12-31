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
	// laterUncheckedID is the restore that the step plants before a restore of
	// another backup.
	laterUncheckedID = "rst-uncheckedbbbbbbbbbbb"
	// uncheckedRestoreCode is the error code of its maintenance answer.
	uncheckedRestoreCode = "restore.data-unchecked"
)

// checkUncheckedRestore proves the way out of a restore whose live data did
// not pass its checks, in an installation that is in maintenance mode: the
// maintenance answer names the restore and the code, the health probes and a
// caller with no credential do not learn it, a leave that does not name the
// restore is refused, and the leave that names it writes an audit entry. A
// server binary also proves the other way out: a restore of another backup.
func checkUncheckedRestore(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	backupID := ""
	if e2e.UseBinaryServer() {
		backupID = runBackupCommand(ctx, t, env)
	}

	plantUncheckedRestore(ctx, t, env, uncheckedRestoreID)

	checkMaintenanceNames(ctx, t, env)
	checkBareAnswersHide(ctx, t, env)
	checkLeaveNeedsTheRestore(ctx, t, env)

	want := "restore " + uncheckedRestoreID + ": " + uncheckedRestoreCode

	status, body, err := env.ServerAPIStatus(ctx, http.MethodGet, "/api/audit/entries?organization=@server", "")
	if err != nil || status != http.StatusOK || !strings.Contains(body, want) ||
		!strings.Contains(body, "acknowledged the risk") {
		t.Fatalf(
			"GET audit answers %d, error %v, want the leave entry of %s with the acknowledged risk: %s",
			status,
			err,
			uncheckedRestoreID,
			body,
		)
	}

	if backupID != "" {
		checkRestoreEndsUnchecked(ctx, t, env, backupID)
	}
}

// uncheckedAnswer is the unchecked restore of the maintenance answer.
type uncheckedAnswer struct {
	ID      string `json:"id"`
	Code    string `json:"failureCode"`
	Message string `json:"message"`
}

// checkMaintenanceNames proves that the maintenance answer names the restore and
// the code, and holds no stored error.
func checkMaintenanceNames(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	status, body, err := env.ServerAPIStatus(ctx, http.MethodGet, "/api/dustpan/v1/maintenance", "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("GET maintenance answers %d %s, error %v, want 200", status, body, err)
	}

	var doc struct {
		UncheckedRestore uncheckedAnswer `json:"uncheckedRestore"`
	}

	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("decode maintenance %q: %v", body, err)
	}

	got := doc.UncheckedRestore
	if got.ID != uncheckedRestoreID || got.Code != uncheckedRestoreCode || got.Message == "" ||
		strings.Contains(body, "planted") {
		t.Fatalf("GET maintenance answers %s, want the restore with its code and no stored error", body)
	}
}

// checkBareAnswersHide proves that a caller with no credential does not learn
// the restore.
func checkBareAnswersHide(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	for _, target := range []struct {
		path string
		want int
	}{
		{"/health/live", http.StatusNoContent},
		{"/health/ready", http.StatusOK},
		{"/api/dustpan/v1/maintenance", http.StatusUnauthorized},
	} {
		status, body, err := env.ServerAPIStatusBare(ctx, http.MethodGet, target.path)
		if err != nil || status != target.want {
			t.Fatalf("GET %s with no credential answers %d, error %v, want %d", target.path, status, err, target.want)
		}

		if strings.Contains(body, uncheckedRestoreID) || strings.Contains(body, uncheckedRestoreCode) {
			t.Fatalf("GET %s with no credential names the restore: %s", target.path, body)
		}
	}
}

// checkLeaveNeedsTheRestore proves that a leave that names no restore or
// another one is refused, and that the leave that names the restore ends the
// mode.
func checkLeaveNeedsTheRestore(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	const leavePath = "/api/dustpan/v1/maintenance/leave"

	for _, body := range []string{"", `{"uncheckedRestore":"rst-bbbbbbbbbbbbbbbbbbbb"}`} {
		status, answer, err := env.ServerAPIStatus(ctx, http.MethodPost, leavePath, body)
		if err != nil || status != http.StatusConflict ||
			!strings.Contains(
				answer,
				"maintenance.restore-unchecked",
			) || !strings.Contains(answer, uncheckedRestoreID) {
			t.Fatalf("POST leave %q answers %d %s, error %v, want 409 with the restore", body, status, answer, err)
		}
	}

	status, answer, err := env.ServerAPIStatus(
		ctx, http.MethodPost, leavePath, `{"uncheckedRestore":"`+uncheckedRestoreID+`"}`,
	)
	if err != nil || status != http.StatusOK || !strings.Contains(answer, `"normal"`) {
		t.Fatalf("POST leave with the restore answers %d %s, error %v, want 200", status, answer, err)
	}
}

// checkRestoreEndsUnchecked proves that `opendustpan restore` of another
// backup works while a restore keeps the mode, and that the mode then has no
// unchecked restore. The operator entered the mode, so it stays.
func checkRestoreEndsUnchecked(ctx context.Context, t *testing.T, env *e2e.Env, backupID string) {
	t.Helper()

	if status, _, body := enterMaintenance(ctx, t, env, ""); status != http.StatusOK {
		t.Fatalf("POST enter answers %d, want 200 (%s)", status, body)
	}

	waitForMaintenanceRefusal(ctx, t, env)
	plantUncheckedRestore(ctx, t, env, laterUncheckedID)

	res := env.RunBinary(ctx, t, "restore", "--server", env.URL, "--ca-file", env.CABundle(), "--backup", backupID)
	if res.ExitCode != 0 {
		t.Fatalf("restore with an unchecked restore exits with %d:\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}

	status, body, err := env.ServerAPIStatus(ctx, http.MethodGet, "/api/dustpan/v1/maintenance", "")
	if err != nil || status != http.StatusOK || !strings.Contains(body, `"maintenance"`) ||
		strings.Contains(body, "uncheckedRestore") {
		t.Fatalf("GET maintenance answers %d %s, error %v, want the mode with no restore", status, body, err)
	}

	leaveMaintenance(ctx, t, env)
}

// plantUncheckedRestore writes a failed restore with unchecked live data to the
// database of the server. No API route makes the check of the restored data
// fail.
func plantUncheckedRestore(ctx context.Context, t *testing.T, env *e2e.Env, id string) {
	t.Helper()

	columns := `INSERT INTO restores (id, state, backup_id, started_at_ms, ended_at_ms, error, data_unchecked)
VALUES ('` + id + `', 'failed', 'bkp-unchecked00000001', 1, 2, 'planted check', `

	dsn := env.DatabaseURL(t)

	file, ok := strings.CutPrefix(dsn, "sqlite:")
	if !ok {
		plantInPostgres(ctx, t, dsn, columns+"TRUE)")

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

// plantInPostgres runs insert in the control schema of the PostgreSQL database
// at dsn.
func plantInPostgres(ctx context.Context, t *testing.T, dsn, insert string) {
	t.Helper()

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

	if _, err := conn.Exec(ctx, insert); err != nil {
		t.Fatalf("plant the restore: %v", err)
	}
}
