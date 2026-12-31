package server_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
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

// runUnchecked makes the planted restore id a restore that still checks its live
// data.
func runUnchecked(t *testing.T, path, id string) {
	t.Helper()

	conn, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}

	const query = `UPDATE restores SET state = 'applying', ended_at_ms = NULL, error = '' WHERE id = ?`

	_, execErr := conn.ExecContext(t.Context(), query, id)
	if err := errors.Join(execErr, conn.Close()); err != nil {
		t.Fatalf("run the unchecked restore %s: %v", id, err)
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
	if len(got) != 3 || got["id"] != id || got["failureCode"] != errcode.RestoreDataUnchecked ||
		got["message"] != backup.UncheckedRestoreMessage {
		t.Fatalf("uncheckedRestore = %v, want the ID %s, the code and the fixed text", got, id)
	}
}

// TestMaintenanceRefusesAHostileUncheckedID proves that a stored restore ID of
// another shape reaches no answer and no audit entry, and that the leave stops.
func TestMaintenanceRefusesAHostileUncheckedID(t *testing.T) {
	t.Parallel()

	stores := openBackupDeps(t)
	fix := newRestoreFixtureWorkers(t, stores, stores.target, nil, restoreFixtureOptions{
		workers: nil, authz: nil, maint: storeMaintenance{store: stores.registry},
	})

	const hostile = "rst-<b>../../hostile"

	plantUncheckedID(t, stores.path, hostile, "backup data is corrupt")
	enterForUnchecked(t, stores, fix.handler)

	// A database outage can also hide the ID. Check why the read failed.
	id, found, err := stores.registry.UncheckedRestore(t.Context())
	if !errors.Is(err, backup.ErrCorrupt) || found || id != "" {
		t.Fatalf("read a hostile restore ID = %q, %t, %v, want no ID and ErrCorrupt", id, found, err)
	}

	for method, path := range map[string]string{
		http.MethodGet: maintenanceURL, http.MethodPost: maintenanceURL + "/leave",
	} {
		status, body := serveRestore(t, fix.handler, method, path, "")
		if status != http.StatusInternalServerError || strings.Contains(body, "hostile") {
			t.Fatalf("%s %s answers %d %s, want 500 with no stored ID", method, path, status, body)
		}
	}

	if state, err := stores.registry.GetState(t.Context()); err != nil || state != maintenance.StateMaintenance {
		t.Fatalf("state after refused leave = %q, %v, want maintenance", state, err)
	}

	_ = leaveObject(t, stores.path, 0)

	fix.audit.mu.Lock()
	defer fix.audit.mu.Unlock()

	for i := range fix.audit.entries {
		entry := &fix.audit.entries[i]
		if strings.Contains(entry.Object, "hostile") || strings.Contains(entry.Reason, "hostile") {
			t.Fatal("the stored restore ID reached the audit log")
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
		t, stores, stores.target, nil, restoreFixtureOptions{workers: nil, authz: deny, maint: nil},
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

// storeMaintenance is a maintenance port over the store of a fixture, so a
// leave runs the check of the store.
type storeMaintenance struct {
	store maintenance.Store
}

// Get implements server.Maintenance.
func (m storeMaintenance) Get(ctx context.Context) (maintenance.State, error) {
	return m.store.GetState(ctx)
}

// Enter implements server.Maintenance.
func (m storeMaintenance) Enter(ctx context.Context, _ bool) (maintenance.EnterResult, error) {
	result := maintenance.EnterResult{Entered: false, Canceled: nil, Left: nil}

	return result, m.store.SetState(ctx, maintenance.StateMaintenance)
}

// Leave implements server.Maintenance.
func (m storeMaintenance) Leave(ctx context.Context) error {
	err := m.store.SetStateIf(ctx, maintenance.StateMaintenance, maintenance.StateNormal)
	if errors.Is(err, maintenance.ErrStateChanged) {
		return nil
	}

	return err
}

// leaveCase is one leave request, in an installation that is in maintenance
// mode unless normal is set. planted is the restore that keeps the mode, or
// empty for none.
type leaveCase struct {
	name, planted, body string
	normal              bool
	status              int
	// code is the error code of a refusal, and restore its argument.
	code, restore string
	// denied and left are the counts of the audit entries.
	denied, left int
	// running reports that the planted restore still checks its live data.
	running bool
}

// leaveCases returns each answer of a leave, with the hostile bodies.
func leaveCases() []leaveCase {
	const (
		keeper = "rst-aaaaaaaaaaaaaaaaaaaa"
		other  = "rst-bbbbbbbbbbbbbbbbbbbb"
	)

	naming := func(id string) string { return `{"uncheckedRestore":"` + id + `"}` }
	bad, conflict := http.StatusBadRequest, http.StatusConflict
	unchecked, none := errcode.MaintenanceRestoreUnchecked, errcode.MaintenanceNoUncheckedRestore
	invalid := errcode.RequestBodyInvalid

	return []leaveCase{
		{"the restore that keeps the mode", keeper, naming(keeper), false, http.StatusOK, "", "", 0, 1, false},
		{"an empty body", keeper, "", false, conflict, unchecked, keeper, 1, 0, false},
		{"an empty object", keeper, "{}", false, conflict, unchecked, keeper, 1, 0, false},
		{"another restore", keeper, naming(other), false, conflict, unchecked, keeper, 1, 0, false},
		{"the running restore", keeper, naming(keeper), false, conflict, unchecked, keeper, 1, 0, true},
		{"an empty body and a running restore", keeper, "", false, conflict, unchecked, keeper, 1, 0, true},
		{"an empty body and no restore", "", "", false, http.StatusOK, "", "", 0, 0, false},
		{"an empty object and no restore", "", "{}", false, http.StatusOK, "", "", 0, 0, false},
		{"a restore that does not keep the mode", "", naming(other), false, conflict, none, "", 1, 0, false},
		{"a restore in normal operation", "", naming(other), true, http.StatusOK, "", "", 0, 0, false},
		{"an empty body in normal operation", "", "", true, http.StatusOK, "", "", 0, 0, false},
		{"an empty ID", keeper, naming(""), false, bad, invalid, "", 0, 0, false},
		{"an uppercase ID", keeper, naming("rst-AAAAAAAAAAAAAAAAAAAA"), false, bad, invalid, "", 0, 0, false},
		{"a longer ID", keeper, naming(keeper + "a"), false, bad, invalid, "", 0, 0, false},
		{"a line break", keeper, naming(keeper + "\\r\\n"), false, bad, invalid, "", 0, 0, false},
		{"a path", keeper, naming("rst-../../../../etc/pass"), false, bad, invalid, "", 0, 0, false},
		{"a number", keeper, `{"uncheckedRestore":1}`, false, bad, invalid, "", 0, 0, false},
		{"an unknown field", keeper, `{"restore":"` + keeper + `"}`, false, bad, invalid, "", 0, 0, false},
		{
			"a repeated field", keeper, `{"uncheckedRestore":"` + other + `","uncheckedRestore":"` + keeper + `"}`,
			false, bad, invalid, "", 0, 0, false,
		},
		{"null", keeper, "null", false, bad, invalid, "", 0, 0, false},
		{
			"a body over the limit", keeper, naming(keeper) + strings.Repeat(" ", 5<<10),
			false, bad, invalid, "", 0, 0, false,
		},
	}
}

// TestLeaveMaintenanceNeedsTheUncheckedRestore proves each answer of a leave,
// the audit entry that it writes, and that a refusal changes nothing.
func TestLeaveMaintenanceNeedsTheUncheckedRestore(t *testing.T) {
	t.Parallel()

	for _, tc := range leaveCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			stores := openBackupDeps(t)
			fix := newRestoreFixtureWorkers(t, stores, stores.target, nil, restoreFixtureOptions{
				workers: nil, authz: nil, maint: storeMaintenance{store: stores.registry},
			})

			if tc.planted != "" {
				plantUncheckedID(t, stores.path, tc.planted, uncheckedError)
			}

			if tc.running {
				runUnchecked(t, stores.path, tc.planted)
			}

			if !tc.normal {
				enterForUnchecked(t, stores, fix.handler)
			}

			status, body := serveRestore(t, fix.handler, http.MethodPost, maintenanceURL+"/leave", tc.body)
			if status != tc.status {
				t.Fatalf("POST leave answers %d, want %d (%s)", status, tc.status, body)
			}

			mustNotLeak(t, body)
			mustLeaveAnswer(t, body, tc)

			mustLeaveEffect(t, stores, fix, tc)
		})
	}
}

// mustLeaveEffect fails the test unless the state and the audit log are those
// that the leave of tc gives.
func mustLeaveEffect(t *testing.T, stores backupStores, fix restoreFixture, tc leaveCase) {
	t.Helper()

	want := maintenance.StateNormal
	if tc.status != http.StatusOK {
		want = maintenance.StateMaintenance
	}

	if state, err := stores.registry.GetState(t.Context()); err != nil || state != want {
		t.Fatalf("state after the leave = %q, %v, want %q", state, err, want)
	}

	if got := deniedLeaves(t, fix.audit, tc); got != tc.denied {
		t.Fatalf("the audit log holds %d denied leaves, want %d", got, tc.denied)
	}

	entry := leaveObject(t, stores.path, tc.left)
	if tc.left == 1 && entry.object != "leave maintenance mode; restore "+tc.planted+": restore.data-unchecked" {
		t.Fatalf("the leave entry names %q, want the restore %s and its code", entry.object, tc.planted)
	}

	if tc.left == 1 && !strings.Contains(entry.reason, "acknowledged the risk") {
		t.Fatalf("the leave entry reason = %q, want the acknowledged risk", entry.reason)
	}
}

// mustLeaveAnswer fails the test unless body holds the code and the argument of
// tc.
func mustLeaveAnswer(t *testing.T, body string, tc leaveCase) {
	t.Helper()

	var doc struct {
		ErrorCode string            `json:"errorCode"`
		ErrorArgs map[string]string `json:"errorArgs"`
	}

	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("decode leave %q: %v", body, err)
	}

	if doc.ErrorCode != tc.code || doc.ErrorArgs["restore"] != tc.restore {
		t.Fatalf("POST leave answers %s, want the code %q and the restore %q", body, tc.code, tc.restore)
	}

	if tc.code != errcode.MaintenanceRestoreUnchecked {
		return
	}

	// No leave ends the mode while the restore runs, so its text must not tell
	// the caller to name the restore.
	waits, names := strings.Contains(body, "wait for its end"), strings.Contains(body, "name the restore")
	if waits != tc.running || names == tc.running {
		t.Fatalf("POST leave answers %s, want the way out of a restore with running = %t", body, tc.running)
	}
}

// deniedLeaves counts the denied entries of a leave, and checks that each names
// the restore and the code of tc.
func deniedLeaves(t *testing.T, log *testAudit, tc leaveCase) int {
	t.Helper()

	log.mu.Lock()
	defer log.mu.Unlock()

	count := 0

	for i := range log.entries {
		entry := &log.entries[i]
		if entry.Outcome != audit.OutcomeDenied {
			continue
		}

		count++

		if entry.Action != string(identity.ActionServerMaintenance) || entry.Reason != tc.code ||
			!strings.Contains(entry.Object, tc.restore) {
			t.Fatalf("denied entry = %+v, want a leave with the code %q", *entry, tc.code)
		}
	}

	return count
}

// TestLeaveMaintenanceNeedsTheBackupTarget proves that a server with no restore
// service does not end the mode for a named restore.
func TestLeaveMaintenanceNeedsTheBackupTarget(t *testing.T) {
	t.Parallel()

	fake := newFakeMaintenance(maintenance.StateMaintenance)
	handler := newMaintenanceHandler(t, fake)

	status, body := serveRestore(t, handler, http.MethodPost, maintenanceURL+"/leave",
		`{"uncheckedRestore":"rst-aaaaaaaaaaaaaaaaaaaa"}`)
	if status != http.StatusServiceUnavailable || !strings.Contains(body, "--backup-target") {
		t.Fatalf("POST leave answers %d %s, want 503 that names the setting", status, body)
	}

	if state, err := fake.Get(t.Context()); err != nil || state != maintenance.StateMaintenance {
		t.Fatalf("state after the leave = %q, %v, want maintenance", state, err)
	}
}

// leaveRecord holds the object and the reason of the last leave audit entry.
type leaveRecord struct {
	object string
	reason string
}

// leaveObject checks the count of the stored audit entries of a leave and
// returns the object and the reason of the last one.
func leaveObject(t *testing.T, path string, want int) leaveRecord {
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
		count int
		entry leaveRecord
	)

	const query = `SELECT count(*), coalesce(max(object), ''), coalesce(max(reason), '') FROM audit_entries
		WHERE object LIKE 'leave maintenance mode;%'`

	if err := conn.QueryRowContext(t.Context(), query).Scan(&count, &entry.object, &entry.reason); err != nil {
		t.Fatalf("read the leave entry: %v", err)
	}

	if count != want {
		t.Fatalf("the audit log holds %d leave entries, want %d", count, want)
	}

	return entry
}

// TestUncheckedRestoreIsInsideTheLimits proves that the ID, the code and the
// text of the server keep the limits that the API description promises.
func TestUncheckedRestoreIsInsideTheLimits(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ value, limit string }{
		"id":          {value: backup.MintRestoreID().String(), limit: `^[A-Za-z0-9_.:-]{1,128}$`},
		"failureCode": {value: errcode.RestoreDataUnchecked, limit: `^[a-z][a-z0-9.-]{0,63}$`},
		"message":     {value: backup.UncheckedRestoreMessage, limit: `^.{1,1000}$`},
	} {
		if !regexp.MustCompile(tc.limit).MatchString(tc.value) {
			t.Errorf("%s %q is outside the limit %s", name, tc.value, tc.limit)
		}
	}
}
