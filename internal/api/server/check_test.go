package server_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
)

// checkBackupDoc decodes a backup check answer in tests.
type checkBackupDoc struct {
	ID       string `json:"id"`
	Complete bool   `json:"complete"`
	Error    string `json:"error"`
}

// readBackupCheck reads the check of id and returns its status and document,
// failing the test when the body is not the check shape.
func readBackupCheck(t *testing.T, fix backupFixture, id string) (int, checkBackupDoc) {
	t.Helper()

	status, body := serveBackup(t, fix.handler, http.MethodGet, "/api/dustpan/v1/backups/"+id+"/check")

	var doc checkBackupDoc

	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("decode backup check %s %q: %v", id, body, err)
	}

	return status, doc
}

// checkBackupStores is a Handler with the stores its backup service runs
// over, so a test can delete target objects after a backup succeeds.
type checkBackupStores struct {
	fixture backupFixture
	stores  backupStores
}

// openCheckFixture builds a Handler with a backup service over fresh stores
// and returns both, so the caller can corrupt the target after a backup.
func openCheckFixture(t *testing.T) checkBackupStores {
	t.Helper()

	stores := openBackupDeps(t)
	fix := newBackupFixture(t, stores, stores.registry, nil)

	return checkBackupStores{fixture: fix, stores: stores}
}

// TestBackupCheckComplete proves the check of a succeeded backup answers
// complete true with its ID.
func TestBackupCheckComplete(t *testing.T) {
	t.Parallel()

	fix := openCheckFixture(t).fixture
	id := startBackup(t, fix.handler)
	pollBackupSucceeded(t, fix.handler, id)

	status, doc := readBackupCheck(t, fix, id)
	if status != http.StatusOK {
		t.Fatalf("GET backup %s check answers %d, want %d", id, status, http.StatusOK)
	}

	if !doc.Complete || doc.ID != id || doc.Error != "" {
		t.Fatalf("backup check = %+v, want complete true for %q with no error", doc, id)
	}
}

// TestBackupCheckCorrupt proves the check of a backup whose manifest is gone
// answers complete false with an error naming the manifest, while the row
// still reads: corrupt and unknown stay apart.
func TestBackupCheckCorrupt(t *testing.T) {
	t.Parallel()

	held := openCheckFixture(t)
	id := startBackup(t, held.fixture.handler)
	pollBackupSucceeded(t, held.fixture.handler, id)

	key, err := blob.ParseKey("backups/" + id + "/1/manifest.json")
	if err != nil {
		t.Fatalf("parse manifest key: %v", err)
	}

	if err := held.stores.target.Delete(t.Context(), key); err != nil {
		t.Fatalf("delete manifest: %v", err)
	}

	status, doc := readBackupCheck(t, held.fixture, id)
	if status != http.StatusOK {
		t.Fatalf("GET backup %s check answers %d, want %d", id, status, http.StatusOK)
	}

	if doc.Complete || doc.ID != id {
		t.Fatalf("backup check = %+v, want complete false for %q", doc, id)
	}

	if !strings.Contains(doc.Error, "manifest") {
		t.Fatalf("backup check error = %q, want it to name the manifest", doc.Error)
	}
}

// TestBackupCheckUnknown proves the check of a well-formed ID with no backup
// row answers 404 like GET /api/dustpan/v1/backups/{id}: callers can tell
// unknown from corrupt.
func TestBackupCheckUnknown(t *testing.T) {
	t.Parallel()

	fix := openCheckFixture(t).fixture

	const id = "bkp-missing000000000001"

	status, body := serveBackup(t, fix.handler, http.MethodGet, "/api/dustpan/v1/backups/"+id+"/check")
	if status != http.StatusNotFound {
		t.Fatalf("GET backup %s check answers %d, want %d (%s)", id, status, http.StatusNotFound, body)
	}

	doc := decodeError(t, body)
	if doc.Code != http.StatusNotFound || doc.Message != "backup not found" {
		t.Fatalf("backup check error = %+v, want code 404 with backup not found", doc)
	}
}

// TestBackupCheckInvalidID proves a malformed ID answers 400 with a fixed
// message, never driver text: the ID never reaches the target.
func TestBackupCheckInvalidID(t *testing.T) {
	t.Parallel()

	fix := openCheckFixture(t).fixture

	// Dots never reach the handler: the mux cleans them first. Every ID
	// below reaches the handler as one segment and must answer 400.
	ids := []string{
		"no-prefix",
		"bkp-bad!id",
		"bkp-" + strings.Repeat("a", 125),
		"-bkp-leading-dash",
	}

	for _, id := range ids {
		status, body := serveBackup(t, fix.handler, http.MethodGet, "/api/dustpan/v1/backups/"+id+"/check")
		if status != http.StatusBadRequest {
			t.Fatalf("GET backup %q check answers %d, want %d (%s)", id, status, http.StatusBadRequest, body)
		}

		const want = "invalid backup ID: use an ID that opendustpan backup printed"

		doc := decodeError(t, body)
		if doc.Code != http.StatusBadRequest || doc.Message != want {
			t.Fatalf("backup check error = %+v, want code 400 with %q", doc, want)
		}
	}
}

// TestBackupCheckOtherFormat proves the check of a backup whose manifest has
// another format number answers complete false, with the text that names the
// format, and not a server error.
func TestBackupCheckOtherFormat(t *testing.T) {
	t.Parallel()

	held := openCheckFixture(t)
	id := startBackup(t, held.fixture.handler)
	pollBackupSucceeded(t, held.fixture.handler, id)

	key, err := blob.ParseKey("backups/" + id + "/1/manifest.json")
	if err != nil {
		t.Fatalf("parse manifest key: %v", err)
	}

	if err := held.stores.target.Delete(t.Context(), key); err != nil {
		t.Fatalf("delete manifest: %v", err)
	}

	other := []byte(`{"id":"` + id + `","format":1}`)

	if err := held.stores.target.Put(t.Context(), key, bytes.NewReader(other)); err != nil {
		t.Fatalf("put manifest of another format: %v", err)
	}

	status, doc := readBackupCheck(t, held.fixture, id)
	if status != http.StatusOK {
		t.Fatalf("GET backup %s check answers %d, want %d", id, status, http.StatusOK)
	}

	if doc.Complete || doc.ID != id {
		t.Fatalf("backup check = %+v, want complete false for %q", doc, id)
	}

	if !strings.Contains(doc.Error, "manifest format 1") {
		t.Fatalf("backup check error = %q, want it to name manifest format 1", doc.Error)
	}
}

// TestBackupCheckRunning proves the check of a backup that has not ended
// answers complete false with a text that says the backup runs, not that the
// data is corrupt.
func TestBackupCheckRunning(t *testing.T) {
	t.Parallel()

	stores := openBackupDeps(t)
	gate := newGateExporter(stores.registry)
	fix := newBackupFixture(t, stores, gate, nil)

	id := startBackup(t, fix.handler)

	waitGateEntered(t, gate)

	status, doc := readBackupCheck(t, fix, id)
	if status != http.StatusOK || doc.Complete || doc.ID != id {
		t.Fatalf("GET backup %s check = %d %+v, want 200 with complete false", id, status, doc)
	}

	if !strings.Contains(doc.Error, "still running") || strings.Contains(doc.Error, "corrupt") ||
		strings.Contains(doc.Error, "live pointer") {
		t.Fatalf("backup check error = %q, want a text that says the backup is still running", doc.Error)
	}

	close(gate.release)
}

// A row created without a durable operation has no recorded expiries.
func TestBackupExpiryCountWithoutOperation(t *testing.T) {
	t.Parallel()
	held := openCheckFixture(t)
	row := failedSeed()
	if err := held.stores.registry.CreateBackup(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "/check"} {
		path := "/api/dustpan/v1/backups/" + row.ID.String() + suffix
		status, body := serveBackup(t, held.fixture.handler, http.MethodGet, path)
		var got struct {
			ExpiryCount       *int `json:"expiryCount"`
			LivingExpiryCount *int `json:"livingExpiryCount"`
		}
		if status != http.StatusOK || json.Unmarshal([]byte(body), &got) != nil || got.ExpiryCount == nil ||
			*got.ExpiryCount != 0 || got.LivingExpiryCount == nil || *got.LivingExpiryCount != 0 {
			t.Errorf("GET %s = %d %s, want 200 with expiryCount 0 and livingExpiryCount 0", path, status, body)
		}
	}
}

// waitStoreClock waits until the clock of the store of ops passed at.
func waitStoreClock(t *testing.T, ops durable.HeartbeatStore, at time.Time) {
	t.Helper()

	tick := time.NewTicker(pollInterval)
	defer tick.Stop()

	for {
		beat, err := ops.LastBeat(t.Context())
		if err != nil {
			t.Fatalf("read the clock of the store: %v", err)
		}

		if beat.Now.After(at) {
			return
		}

		<-tick.C
	}
}

// expireBackupClaims claims the backup operation n times with a lease that
// ends, and then records a sign of life of its holder. The next claim counts
// the last expiry.
func expireBackupClaims(t *testing.T, ops *sqlite.DurableOperations, n int) {
	t.Helper()

	const owner = "instance-late"

	for range n {
		held, err := ops.Claim(t.Context(), durable.ClaimRequest{
			Owner: owner, Kinds: []durable.Kind{backup.OperationKind}, MaxVersions: nil,
			Lease: 5 * time.Millisecond, TakeCanceled: false,
		})
		if err != nil {
			t.Fatalf("claim the backup: %v", err)
		}

		waitStoreClock(t, ops, held.Claim.ExpiresAt)

		if err := ops.Beat(t.Context(), owner, time.Minute); err != nil {
			t.Fatalf("record the sign of life: %v", err)
		}
	}
}

// TestStuckBackupShowsItsCount proves that a backup that ended because one step
// ran in too many claims still shows their count after its end.
func TestStuckBackupShowsItsCount(t *testing.T) {
	t.Parallel()

	stores := openBackupDeps(t)
	ops := stores.registry.DurableOperations()
	id := startBackup(t, newBackupFixtureWorkers(t, stores, stores.registry, nil, backupFixtureOptions{
		workers: nil, authz: nil, noWork: true,
	}).handler)

	expireBackupClaims(t, ops, durable.StuckStepLimit)

	handler := newBackupFixture(t, stores, stores.registry, nil).handler
	want := durable.StuckStepError{Step: backup.StepWrite, Expiries: durable.StuckStepLimit}.Error()

	if doc := pollBackupState(t, handler, id, backup.StateFailed); doc.Error != want {
		t.Fatalf("error of the backup = %q, want %q", doc.Error, want)
	}

	for _, suffix := range []string{"", "/check"} {
		path := "/api/dustpan/v1/backups/" + id + suffix
		if status, body := serveBackup(t, handler, http.MethodGet, path); status != http.StatusOK ||
			!strings.Contains(body, `"livingExpiryCount":20`) {
			t.Errorf("GET %s = %d %s, want 200 with livingExpiryCount 20", path, status, body)
		}
	}
}
