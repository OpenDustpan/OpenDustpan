package server_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/ident"
)

// htmlReason is a stored reason of a cleanup wait of printable ASCII
// that holds HTML and quotes. The JSON answer escapes it.
const htmlReason = "</script><img src=x onerror=alert(1)>\"&'"

// plantCleanupWait stores a failed restore with the reason wait of its last
// cleanup wait, as a damaged row or a row of another version would. It uses
// a second connection to the database file of the fixture, because the store
// refuses such a reason.
func plantCleanupWait(t *testing.T, path, wait string) string {
	t.Helper()

	conn, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close database: %v", closeErr)
		}
	})

	id := ident.NewID("rst-")

	const query = `INSERT INTO restores
		(id, state, backup_id, started_at_ms, ended_at_ms, cleanup_deferrals, cleanup_wait)
		VALUES (?, 'failed', ?, 1, 2, 3, ?)`

	if _, execErr := conn.ExecContext(t.Context(), query, id, unreadableBackupID, wait); execErr != nil {
		t.Fatalf("plant the cleanup wait of restore %s: %v", id, execErr)
	}

	return id
}

// cleanupWaitJSON decodes the cleanup waits of a restore answer in tests.
type cleanupWaitJSON struct {
	Deferrals int    `json:"deferrals"`
	LastWait  string `json:"lastWait"`
}

// cleanupWaitDoc decodes the cleanup part of a restore answer in tests.
type cleanupWaitDoc struct {
	Cleanup cleanupWaitJSON `json:"cleanup"`
}

// TestGetRestoreEscapesStoredCleanupWait reads a restore whose stored reason
// of the last cleanup wait holds HTML and quotes, and expects the JSON answer
// to escape it: no raw HTML reaches the body, and the value decodes back
// unchanged.
func TestGetRestoreEscapesStoredCleanupWait(t *testing.T) {
	t.Parallel()

	stores := openBackupDeps(t)
	fix := newRestoreFixtureOver(t, stores, stores.target)
	id := plantCleanupWait(t, stores.path, htmlReason)

	status, body := serveRestore(t, fix.handler, http.MethodGet, "/api/dustpan/v1/restores/"+id, "")
	if status != http.StatusOK {
		t.Fatalf("GET restore answers %d, want %d (%s)", status, http.StatusOK, body)
	}

	for _, raw := range []string{"<", ">", "&"} {
		if strings.Contains(body, raw) {
			t.Fatalf("GET restore body holds the raw text %q: %s", raw, body)
		}
	}

	var doc cleanupWaitDoc

	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("decode restore %s %q: %v", id, body, err)
	}

	if doc.Cleanup.LastWait != htmlReason || doc.Cleanup.Deferrals != 3 {
		t.Fatalf("cleanup = %+v, want 3 deferrals and the stored wait %q", doc.Cleanup, htmlReason)
	}
}

// TestGetRestoreRefusesHostileStoredCleanupWait reads restores whose stored
// reason of the last cleanup wait holds a byte that is not printable ASCII,
// as a damaged row would. The JSON encoder does not escape every such
// character, so the handler refuses the row, and no part of the reason
// reaches the body.
func TestGetRestoreRefusesHostileStoredCleanupWait(t *testing.T) {
	t.Parallel()

	stores := openBackupDeps(t)
	fix := newRestoreFixtureOver(t, stores, stores.target)

	hostile := map[string]string{
		"a bidi override":  "a\u202eb",
		"a line separator": "a\u2028b",
		"a NEL":            "a\u0085b",
		"a DEL":            "a\x7fb",
		"an escape":        "a\x1b[31mb",
		"a line break":     "a\r\nb",
		"invalid UTF-8":    "a\xffb",
	}

	for name, wait := range hostile {
		id := plantCleanupWait(t, stores.path, wait)

		status, body := serveRestore(t, fix.handler, http.MethodGet, "/api/dustpan/v1/restores/"+id, "")
		if status != http.StatusInternalServerError {
			t.Fatalf("GET restore with %s answers %d, want %d (%s)", name, status, http.StatusInternalServerError, body)
		}

		if strings.Contains(body, "lastWait") || strings.Contains(body, wait) {
			t.Fatalf("GET restore with %s holds the stored wait: %s", name, body)
		}
	}
}
