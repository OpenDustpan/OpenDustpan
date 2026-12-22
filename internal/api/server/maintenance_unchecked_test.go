package server_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
)

const (
	// uncheckedPath and uncheckedHost stand for the parts of a file error and
	// of a driver error that no maintenance answer may hold.
	uncheckedPath = "/var/lib/dustpan/blobs/ns-a"
	uncheckedHost = "db-7.internal.example"
	// uncheckedError is a stored error text with both parts, as a damaged row
	// or a row of another version could hold.
	uncheckedError = "open " + uncheckedPath + ": dial tcp " + uncheckedHost + ":5432: connection refused"

	maintenanceURL = "/api/dustpan/v1/maintenance"
)

// uncheckedDoc decodes a maintenance answer in tests.
type uncheckedDoc struct {
	State            string            `json:"state"`
	UncheckedRestore map[string]string `json:"uncheckedRestore"`
}

// plantUnchecked stores a failed restore whose live data did not pass its
// checks, with the error text, and moves the stored installation state to
// maintenance mode. It uses a second connection to the database file, because
// no restore writes such a text.
func plantUnchecked(t *testing.T, path, text string) string {
	t.Helper()

	id := ident.NewID("rst-")
	plantUncheckedID(t, path, id, text)

	return id
}

// plantUncheckedID is plantUnchecked with the restore ID of the caller.
func plantUncheckedID(t *testing.T, path, id, text string) {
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

	const query = `INSERT INTO restores
		(id, state, backup_id, started_at_ms, ended_at_ms, error, data_unchecked)
		VALUES (?, 'failed', ?, 1, 2, ?, 1)`

	if _, execErr := conn.ExecContext(t.Context(), query, id, unreadableBackupID, text); execErr != nil {
		t.Fatalf("plant the unchecked restore %s: %v", id, execErr)
	}
}

// enterForUnchecked moves the installation of the stores and of the handler to
// maintenance mode.
func enterForUnchecked(t *testing.T, stores backupStores, handler testHandler) {
	t.Helper()

	if err := stores.registry.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
		t.Fatalf("enter maintenance mode in the store: %v", err)
	}

	if status, body := serveRestore(t, handler, http.MethodPost, maintenanceURL+"/enter", ""); status != http.StatusOK {
		t.Fatalf("POST enter answers %d, want %d (%s)", status, http.StatusOK, body)
	}
}

// mustNotLeak fails the test when body holds a part of the stored error text.
func mustNotLeak(t *testing.T, body string) {
	t.Helper()

	for _, part := range []string{uncheckedPath, uncheckedHost, "connection refused"} {
		if strings.Contains(body, part) {
			t.Fatalf("the answer holds %q of the stored error: %s", part, body)
		}
	}
}

// TestMaintenanceNamesTheUncheckedRestore proves that the maintenance answer
// names the restore that keeps the mode, with a stable code and a fixed text,
// and that no part of the stored error of the restore reaches the answer.
func TestMaintenanceNamesTheUncheckedRestore(t *testing.T) {
	t.Parallel()

	stores := openBackupDeps(t)
	fix := newRestoreFixtureOver(t, stores, stores.target)
	id := plantUnchecked(t, stores.path, uncheckedError)

	status, body := serveRestore(t, fix.handler, http.MethodGet, maintenanceURL, "")
	if status != http.StatusOK || strings.Contains(body, "uncheckedRestore") {
		t.Fatalf("GET maintenance in normal operation answers %d %s, want 200 with no restore", status, body)
	}

	enterForUnchecked(t, stores, fix.handler)

	status, body = serveRestore(t, fix.handler, http.MethodGet, maintenanceURL, "")
	if status != http.StatusOK {
		t.Fatalf("GET maintenance answers %d, want %d (%s)", status, http.StatusOK, body)
	}

	mustNotLeak(t, body)

	// Clients read this example answer, so the server gives exactly its shape.
	want, err := os.ReadFile("testdata/maintenance-unchecked-restore.json")
	if err != nil {
		t.Fatalf("read the example answer: %v", err)
	}

	var compact bytes.Buffer

	if err := json.Compact(&compact, want); err != nil {
		t.Fatalf("compact the example answer: %v", err)
	}

	example := strings.Replace(compact.String(), "rst-kxhi2mzykvpfartzahi4", id, 1)
	if strings.TrimSpace(body) != example {
		t.Fatalf("GET maintenance answers %s, want the example %s", body, example)
	}

	var doc uncheckedDoc

	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("decode maintenance %q: %v", body, err)
	}

	got := doc.UncheckedRestore
	if len(got) != 3 || got["id"] != id || got["code"] != errcode.RestoreDataUnchecked ||
		got["message"] != backup.UncheckedRestoreMessage {
		t.Fatalf("uncheckedRestore = %v, want the ID %s, the code and the fixed text", got, id)
	}
}

// TestMaintenanceRefusesAHostileUncheckedID proves that a stored restore ID of
// another shape reaches no answer and no audit entry, and that the leave stops.
func TestMaintenanceRefusesAHostileUncheckedID(t *testing.T) {
	t.Parallel()

	stores := openBackupDeps(t)
	fix := newRestoreFixtureOver(t, stores, stores.target)

	const hostile = "rst-<b>../../hostile"

	plantUncheckedID(t, stores.path, hostile, "backup data is corrupt")
	enterForUnchecked(t, stores, fix.handler)

	for method, path := range map[string]string{
		http.MethodGet: maintenanceURL, http.MethodPost: maintenanceURL + "/leave",
	} {
		status, body := serveRestore(t, fix.handler, method, path, "")
		if status < http.StatusInternalServerError || strings.Contains(body, "hostile") {
			t.Fatalf("%s %s answers %d %s, want a server error with no stored ID", method, path, status, body)
		}
	}
}

// TestMaintenanceHidesTheUncheckedRestore proves that a caller with no
// credential and a principal without the maintenance right get a refusal that
// does not name the restore.
func TestMaintenanceHidesTheUncheckedRestore(t *testing.T) {
	t.Parallel()

	stores := openBackupDeps(t)
	fix := newRestoreFixtureOver(t, stores, stores.target)
	id := plantUnchecked(t, stores.path, uncheckedError)
	enterForUnchecked(t, stores, fix.handler)

	deny := selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionServerMaintenance: true}}
	denied := newRestoreFixtureWorkers(
		t, stores, stores.target, nil, restoreFixtureOptions{workers: nil, authz: deny},
	)

	status, body := serveRestoreNoAuth(t, fix.handler, http.MethodGet, maintenanceURL, "")
	if status != http.StatusUnauthorized || strings.Contains(body, id) {
		t.Fatalf("GET maintenance with no credential answers %d %s, want 401 with no restore", status, body)
	}

	mustNotLeak(t, body)

	for method, path := range map[string]string{
		http.MethodGet: maintenanceURL, http.MethodPost: maintenanceURL + "/leave",
	} {
		status, body = serveRestore(t, denied.handler, method, path, "")
		if status != http.StatusForbidden || strings.Contains(body, id) {
			t.Fatalf("%s %s without the right answers %d %s, want 403 with no restore", method, path, status, body)
		}

		mustNotLeak(t, body)
	}
}

// TestLeaveMaintenanceNamesTheUncheckedRestore proves that a leave of the mode
// that an unchecked restore keeps writes one audit entry that names the
// restore, also when the stored error is not a text that a restore writes.
func TestLeaveMaintenanceNamesTheUncheckedRestore(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ text, want string }{
		"a failed check":      {text: "backup data is corrupt", want: "failed: backup data is corrupt"},
		"an escape character": {text: "a\x1b[31mb\r\nc", want: "failed: "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			stores := openBackupDeps(t)
			fix := newRestoreFixtureOver(t, stores, stores.target)
			id := plantUnchecked(t, stores.path, tc.text)
			enterForUnchecked(t, stores, fix.handler)

			status, body := serveRestore(t, fix.handler, http.MethodPost, maintenanceURL+"/leave", "")
			if status != http.StatusOK {
				t.Fatalf("POST leave answers %d, want %d (%s)", status, http.StatusOK, body)
			}

			object := leaveObject(t, stores.path)
			if !strings.Contains(object, "restore "+id+" "+tc.want) || strings.Contains(object, "\x1b") {
				t.Fatalf("the leave entry names %q, want the restore %s and %q", object, id, tc.want)
			}
		})
	}
}

// leaveObject returns the object of the one stored audit entry of a leave.
func leaveObject(t *testing.T, path string) string {
	t.Helper()

	conn, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close database: %v", closeErr)
		}
	}()

	var (
		count  int
		object string
	)

	const query = `SELECT count(*), coalesce(max(object), '') FROM audit_entries
		WHERE object LIKE 'leave maintenance mode;%'`

	if err := conn.QueryRowContext(t.Context(), query).Scan(&count, &object); err != nil {
		t.Fatalf("read the leave entry: %v", err)
	}

	if count != 1 {
		t.Fatalf("the audit log holds %d leave entries, want 1", count)
	}

	return object
}
