package server_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/admit"
	"opendustpan.org/opendustpan/internal/api/admit/admittest"
	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
)

// codedErrorDoc decodes the error answer with its code and arguments.
type codedErrorDoc struct {
	Message   string            `json:"message"`
	ErrorCode string            `json:"errorCode"`
	ErrorArgs map[string]string `json:"errorArgs"`
}

// restoreRefusals returns the entries of the restore action that the audit
// fake holds.
func restoreRefusals(a *testAudit) []audit.Entry {
	a.mu.Lock()
	defer a.mu.Unlock()

	var out []audit.Entry

	for i := range a.entries {
		e := a.entries[i]
		if e.Action == string(identity.ActionServerRestore) {
			out = append(out, e)
		}
	}

	return out
}

// TestBackupSecondStartNamesTheRunningBackup proves that the 409 of a second
// backup start has the code backup.already-running and the ID of the running
// backup, in the arguments and in the text, and that the text does not tell
// the caller to start again.
func TestBackupSecondStartNamesTheRunningBackup(t *testing.T) {
	t.Parallel()

	stores := openBackupDeps(t)
	gate := newGateExporter(stores.registry)
	fix := newBackupFixture(t, stores, gate, nil)

	id := startBackup(t, fix.handler)
	waitGateEntered(t, gate)

	status, body := serveBackup(t, fix.handler, http.MethodPost, "/api/dustpan/v1/backups")
	if status != http.StatusConflict {
		t.Fatalf("second POST answers %d, want %d (%s)", status, http.StatusConflict, body)
	}

	var doc codedErrorDoc
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}

	if doc.ErrorCode != "backup.already-running" || doc.ErrorArgs["backup"] != id {
		t.Fatalf("second POST error = %+v, want backup.already-running naming %s", doc, id)
	}

	if !strings.Contains(doc.Message, id) || strings.Contains(doc.Message, "again") {
		t.Fatalf("second POST message %q, want the backup ID and no advice to start again", doc.Message)
	}

	close(gate.release)

	pollBackupSucceeded(t, fix.handler, id)
}

// TestRestoreStartRefusalWritesAnAuditEntry proves that each refusal of a
// restore start writes one entry of the action server:restore: the outcome
// denied for a refusal of the request, and failure for a failure of the
// server. The entry names the backup and holds no pointer text.
func TestRestoreStartRefusalWritesAnAuditEntry(t *testing.T) {
	t.Parallel()

	const pointerText = "pointer-secret-text"

	tests := []struct {
		name    string
		backup  string
		pointer string
		status  int
		outcome audit.Outcome
	}{
		{"not found", "bkp-absent00000000001", "", http.StatusNotFound, audit.OutcomeDenied},
		{
			"unreadable pointer",
			"bkp-badpointer0000002",
			pointerText,
			http.StatusInternalServerError,
			audit.OutcomeFailure,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			stores := openBackupDeps(t)
			putLivePointer(t, stores, tc.backup, tc.pointer)
			fix := newRestoreFixtureOver(t, stores, stores.target)

			status, body := serveRestore(
				t, fix.handler, http.MethodPost, "/api/dustpan/v1/restores", `{"backupID":"`+tc.backup+`"}`,
			)
			if status != tc.status {
				t.Fatalf("POST restores answers %d %s, want %d", status, body, tc.status)
			}

			checkRefusalEntry(t, fix.audit, tc.backup, tc.outcome, pointerText)
		})
	}
}

// TestRestoreStartWhileBackupRunsWritesAnAuditEntry proves that a start for a
// backup that runs is refused with an entry of the outcome denied.
func TestRestoreStartWhileBackupRunsWritesAnAuditEntry(t *testing.T) {
	t.Parallel()

	stores := openBackupDeps(t)
	gate := newGateExporter(stores.registry)
	fix := newBackupFixture(t, stores, gate, nil)
	restores := newRestoreFixtureOver(t, stores, stores.target)

	id := startBackup(t, fix.handler)
	waitGateEntered(t, gate)

	status, body := serveRestore(
		t, restores.handler, http.MethodPost, "/api/dustpan/v1/restores", `{"backupID":"`+id+`"}`,
	)
	if status != http.StatusConflict || !strings.Contains(body, "backup.still-running") {
		t.Fatalf("POST restores answers %d %s, want 409 backup.still-running", status, body)
	}

	checkRefusalEntry(t, restores.audit, id, audit.OutcomeDenied, "")

	close(gate.release)
}

// TestSecondRestoreStartNamesTheRunningRestoreAndIsAudited proves that a start
// while a restore runs answers 409 with restore.already-running and the ID of
// the running restore, and writes an entry of the outcome denied.
func TestSecondRestoreStartNamesTheRunningRestoreAndIsAudited(t *testing.T) {
	t.Parallel()

	stores := openBackupDeps(t)
	gate := make(chan struct{})
	released := false

	defer func() {
		if !released {
			close(gate)
		}
	}()

	plain := newRestoreFixtureOver(t, stores, stores.target)
	backupID := backup.ID("bkp-gated0000000000002")

	if _, err := plain.backups.Run(t.Context(), backupID); err != nil {
		t.Fatalf("run backup %s: %v", backupID, err)
	}

	fix := newRestoreFixtureOver(
		t, stores, &gatedRestoreTarget{inner: stores.target, gate: gate, reached: nil, reads: atomic.Int32{}},
	)

	first := startRestore(t, fix.handler, `{"backupID":"`+backupID.String()+`"}`)

	status, body := serveRestore(
		t, fix.handler, http.MethodPost, "/api/dustpan/v1/restores", `{"backupID":"bkp-other00000000000003"}`,
	)
	if status != http.StatusConflict {
		t.Fatalf("second POST restores answers %d %s, want 409", status, body)
	}

	var doc codedErrorDoc
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}

	if doc.ErrorCode != "restore.already-running" || doc.ErrorArgs["restore"] != first.ID {
		t.Fatalf("second POST error = %+v, want restore.already-running naming %s", doc, first.ID)
	}

	checkRefusalEntry(t, fix.audit, "bkp-other00000000000003", audit.OutcomeDenied, "")

	close(gate)

	released = true

	waitRestoreState(t, fix.handler, first.ID, "succeeded")
}

// checkRefusalEntry proves that a refusal entry for backupID with the outcome
// want is in a, and that no field of it holds secret or an object key.
func checkRefusalEntry(t *testing.T, a *testAudit, backupID string, want audit.Outcome, secret string) {
	t.Helper()

	var found []audit.Entry

	refusals := restoreRefusals(a)

	for i := range refusals {
		e := refusals[i]
		if e.Outcome != audit.OutcomeSuccess && strings.Contains(e.Object, backupID) {
			found = append(found, e)
		}
	}

	if len(found) != 1 {
		t.Fatalf("refusal entries for %s = %d, want 1 (%+v)", backupID, len(found), restoreRefusals(a))
	}

	entry := found[0]
	if entry.Outcome != want || entry.Reason == "" || entry.Namespace != audit.ServerScope {
		t.Fatalf("entry = %+v, want outcome %s, a reason and the server scope", entry, want)
	}

	text := fmt.Sprintf("%+v", entry)
	if (secret != "" && strings.Contains(text, secret)) || strings.Contains(text, "live.json") {
		t.Fatalf("entry %s holds pointer text or an object key", text)
	}
}

// TestStartRefinementKeepsTheOtherKind proves that the refinement of a start
// names only an operation of its own kind. The backup routes need
// server:backup and the restore routes need server:restore, so the answer of
// one start must not hold the ID of the other kind. Each case fails when the
// kind check of its refinement is removed.
func TestStartRefinementKeepsTheOtherKind(t *testing.T) {
	t.Parallel()

	t.Run("a backup start does not name the running restore", func(t *testing.T) {
		t.Parallel()

		stores := openBackupDeps(t)
		gate := make(chan struct{})

		plain := newRestoreFixtureOver(t, stores, stores.target)
		backupID := backup.ID("bkp-gated0000000000004")

		if _, err := plain.backups.Run(t.Context(), backupID); err != nil {
			t.Fatalf("run backup %s: %v", backupID, err)
		}

		fix := newRestoreFixtureOver(
			t, stores, &gatedRestoreTarget{inner: stores.target, gate: gate, reached: nil, reads: atomic.Int32{}},
		)

		first := startRestore(t, fix.handler, `{"backupID":"`+backupID.String()+`"}`)

		got := apiserver.RefineBackupStartErrorForTest(t.Context(), fix.handler.Handler, backup.ErrRestoreRunning)

		close(gate)
		waitRestoreState(t, fix.handler, first.ID, "succeeded")

		if !errors.Is(got, backup.ErrRestoreRunning) || strings.Contains(got.Error(), first.ID) {
			t.Fatalf("refined backup start = %v, want the plain ErrRestoreRunning without %s", got, first.ID)
		}
	})

	t.Run("a restore start does not name the running backup", func(t *testing.T) {
		t.Parallel()

		stores := openBackupDeps(t)
		gate := newGateExporter(stores.registry)
		fix := newBackupFixture(t, stores, gate, nil)
		restores := newRestoreFixtureOver(t, stores, stores.target)

		id := startBackup(t, fix.handler)
		waitGateEntered(t, gate)

		got := apiserver.RefineRestoreStartErrorForTest(t.Context(), restores.handler.Handler, backup.ErrAlreadyRunning)

		close(gate.release)
		pollBackupSucceeded(t, fix.handler, id)

		if !errors.Is(got, backup.ErrAlreadyRunning) || strings.Contains(got.Error(), id) {
			t.Fatalf("refined restore start = %v, want the plain ErrAlreadyRunning without %s", got, id)
		}
	})
}

// TestRestoreStartRefusedBeforeTheServiceIsAudited proves that a restore start
// that the handler refuses before the restore service writes one entry of the
// action server:restore, and that an entry for a body that is not valid names
// no text of the body.
func TestRestoreStartRefusedBeforeTheServiceIsAudited(t *testing.T) {
	t.Parallel()

	const hostile = "bkp-..\\r\\nforged"

	tests := []struct {
		name    string
		body    string
		workers bool
		status  int
		outcome audit.Outcome
		object  string
	}{
		{
			"body not valid", `{"backupID":"` + hostile + `"}`, false,
			http.StatusBadRequest, audit.OutcomeDenied, "restore refused",
		},
		{"no backup ID", `{}`, false, http.StatusBadRequest, audit.OutcomeDenied, "restore refused"},
		{
			"no worker admits the start", `{"backupID":"bkp-missing000000000005"}`, true,
			http.StatusServiceUnavailable, audit.OutcomeFailure, "restore of backup bkp-missing000000000005 refused",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			stores := openBackupDeps(t)

			var workers apiserver.WorkerSource
			if tc.workers {
				workers = workerSource{Source: &admittest.Source{Err: admit.Draining(10 * time.Second)}}
			}

			fix := newRestoreFixtureWorkers(
				t, stores, stores.target, nil, restoreFixtureOptions{workers: workers, authz: nil, maint: nil},
			)

			status, body := serveRestore(t, fix.handler, http.MethodPost, "/api/dustpan/v1/restores", tc.body)
			if status != tc.status {
				t.Fatalf("POST restores answers %d %s, want %d", status, body, tc.status)
			}

			checkOneRefusal(t, fix.audit, tc.outcome, tc.object)
		})
	}
}

// checkOneRefusal proves that a holds one entry of the restore action, with
// the outcome want and the object object, and that it holds no text of a
// forged body.
func checkOneRefusal(t *testing.T, a *testAudit, want audit.Outcome, object string) {
	t.Helper()

	refusals := restoreRefusals(a)
	if len(refusals) != 1 {
		t.Fatalf("restore entries = %+v, want 1", refusals)
	}

	e := refusals[0]
	if e.Outcome != want || e.Object != object || e.Namespace != audit.ServerScope {
		t.Fatalf("entry = %+v, want outcome %s and object %q", e, want, object)
	}

	if strings.Contains(fmt.Sprintf("%+v", e), "forged") {
		t.Fatalf("entry %+v holds text of the body", e)
	}
}

// TestAuditRefusedRestoreNamesOnlyABackupID proves that the entry of a refused
// restore names a backup only when its ID is a backup ID, also when the caller
// of the entry does no check before it.
func TestAuditRefusedRestoreNamesOnlyABackupID(t *testing.T) {
	t.Parallel()

	tests := []struct{ name, id, object string }{
		{"line break", "bkp-x\r\nforged", "restore refused"},
		{"path", "../../forged", "restore refused"},
		{"not a backup", "rst-forged0000000000001", "restore refused"},
		{"empty", "", "restore refused"},
		{"backup ID", "bkp-valid00000000000006", "restore of backup bkp-valid00000000000006 refused"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			stores := openBackupDeps(t)
			fix := newRestoreFixtureOver(t, stores, stores.target)

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/dustpan/v1/restores", http.NoBody)
			principal, err := subjectAuthenticator{}.AuthenticateToken(t.Context(), "admin")
			if err != nil {
				t.Fatalf("principal: %v", err)
			}

			apiserver.AuditRefusedRestoreForTest(req, fix.handler.Handler, principal, tc.id, backup.ErrNotFound)

			refusals := restoreRefusals(fix.audit)
			if len(refusals) != 1 || refusals[0].Object != tc.object {
				t.Fatalf("restore entries = %+v, want one with object %q", refusals, tc.object)
			}
		})
	}
}
