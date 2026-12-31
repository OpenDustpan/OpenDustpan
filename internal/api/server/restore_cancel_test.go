package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/errcode/errcodetest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
)

// cancelPath returns the cancel route of the restore id.
func cancelPath(id string) string {
	return "/api/dustpan/v1/restores/" + id + "/cancel"
}

// TestCancelRestoreBeforeTheSwap proves that a cancel before the swap answers
// 202 with the restore ID, that the restore ends failed with the cancel text,
// that a second cancel answers 202 again, and that each cancel writes an
// audit entry.
func TestCancelRestoreBeforeTheSwap(t *testing.T) {
	t.Parallel()

	stores := openBackupDeps(t)
	gate := make(chan struct{})
	released := false

	defer func() {
		if !released {
			close(gate)
		}
	}()

	// The backup runs over the plain target, so the restore finds a live
	// pointer and a manifest, and the gate holds it in its stage step,
	// before the swap. A backup that does not exist fails the restore at its
	// first read, before the gate, and the cancel then races the worker.
	plain := newRestoreFixtureOver(t, stores, stores.target)

	backupID := backup.ID("bkp-cancel0000000000002")
	if _, err := plain.backups.Run(t.Context(), backupID); err != nil {
		t.Fatalf("run backup %s: %v", backupID, err)
	}

	fix := newRestoreFixtureOver(
		t,
		stores,
		&gatedRestoreTarget{inner: stores.target, gate: gate, reached: nil, reads: atomic.Int32{}},
	)
	doc := startRestore(t, fix.handler, `{"backupID":"`+backupID.String()+`"}`)

	for range 2 {
		status, body := serveRestore(t, fix.handler, http.MethodPost, cancelPath(doc.ID), "")
		if status != http.StatusAccepted {
			t.Fatalf("POST cancel answers %d, want %d (%s)", status, http.StatusAccepted, body)
		}

		var answer struct {
			ID string `json:"id"`
		}

		if err := json.Unmarshal([]byte(body), &answer); err != nil || answer.ID != doc.ID {
			t.Fatalf("POST cancel answers %q, want the id %s: %v", body, doc.ID, err)
		}
	}

	close(gate)
	released = true

	failed := waitRestoreState(t, fix.handler, doc.ID, "failed")
	if failed.Error != backup.RestoreCanceledText {
		t.Fatalf("canceled restore error = %q, want %q", failed.Error, backup.RestoreCanceledText)
	}

	if got := cancelEntries(t, fix, doc.ID, audit.OutcomeSuccess); got != 2 {
		t.Fatalf("cancel audit entries = %d, want 2", got)
	}
}

// TestCancelRestoreAfterTheSwap proves that a cancel after the swap answers
// 409 with restore.swapped, that the restore still succeeds, and that the
// refused cancel writes a failure entry.
func TestCancelRestoreAfterTheSwap(t *testing.T) {
	t.Parallel()

	reached := make(chan struct{})
	release := make(chan struct{})

	var once atomic.Bool

	stores := openBackupDeps(t)
	fix := newRestoreFixtureHooked(t, stores, stores.target, func(ctx context.Context) error {
		if once.CompareAndSwap(false, true) {
			close(reached)
		}

		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})

	backupID := backup.ID("bkp-cancel0000000000001")
	if _, err := fix.backups.Run(t.Context(), backupID); err != nil {
		t.Fatalf("run backup %s: %v", backupID, err)
	}

	doc := startRestore(t, fix.handler, `{"backupID":"`+backupID.String()+`"}`)

	select {
	case <-reached:
	case <-t.Context().Done():
		t.Fatalf("restore %s never reached the after-apply step", doc.ID)
	}

	status, body := serveRestore(t, fix.handler, http.MethodPost, cancelPath(doc.ID), "")

	close(release)

	errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, http.StatusConflict, []byte(body),
		errcodetest.Want{Code: errcode.RestoreSwapped, Args: map[string]any{"restore": doc.ID}, RequestBody: nil})

	if status != http.StatusConflict {
		t.Fatalf("POST cancel answers %d, want %d (%s)", status, http.StatusConflict, body)
	}

	waitRestoreState(t, fix.handler, doc.ID, "succeeded")

	if got := cancelEntries(t, fix, doc.ID, audit.OutcomeFailure); got != 1 {
		t.Fatalf("refused cancel audit entries = %d, want 1", got)
	}
}

// TestCancelRestoreAfterTheEnd proves that a cancel of a restore that ended
// answers 409 with restore.ended.
func TestCancelRestoreAfterTheEnd(t *testing.T) {
	t.Parallel()

	fix := newRestoreFixture(t)
	doc := startRestore(t, fix.handler, `{"backupID":"bkp-missing000000000001"}`)
	waitRestoreState(t, fix.handler, doc.ID, "failed")

	status, body := serveRestore(t, fix.handler, http.MethodPost, cancelPath(doc.ID), "")
	if status != http.StatusConflict {
		t.Fatalf("POST cancel answers %d, want %d (%s)", status, http.StatusConflict, body)
	}

	errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, http.StatusConflict, []byte(body),
		errcodetest.Want{Code: errcode.RestoreEnded, Args: map[string]any{"restore": doc.ID}, RequestBody: nil})
}

// TestCancelRestoreUnknownAnswers404 proves that a cancel of an unknown
// restore ID, or of an ID that cannot be a restore ID, answers 404 and writes
// no audit entry.
func TestCancelRestoreUnknownAnswers404(t *testing.T) {
	t.Parallel()

	fix := newRestoreFixture(t)

	for _, id := range []string{
		backup.MintRestoreID().String(),
		"rst-NOTVALID",
		"bkp-aaaaaaaaaaaaaaaaaaaa",
		"rst-aaaaaaaaaaaaaaaaaaaa%0Ainjected",
	} {
		status, body := serveRestore(t, fix.handler, http.MethodPost, cancelPath(id), "")
		if status != http.StatusNotFound {
			t.Fatalf("POST cancel %q answers %d, want %d (%s)", id, status, http.StatusNotFound, body)
		}
	}

	listing, err := fix.audit.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit entries: %v", err)
	}

	for i := range listing.Entries {
		if object := listing.Entries[i].Object; strings.HasPrefix(object, "cancel of restore") {
			t.Fatalf("audit entry %q for an unknown restore", object)
		}
	}
}

// cancelEntries counts the audit entries of cancels of the restore id with
// the outcome want.
func cancelEntries(t *testing.T, fix restoreFixture, id string, want audit.Outcome) int {
	t.Helper()

	listing, err := fix.audit.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit entries: %v", err)
	}

	n := 0

	for i := range listing.Entries {
		if entry := &listing.Entries[i]; entry.Object == "cancel of restore "+id && entry.Outcome == want {
			n++
		}
	}

	return n
}

// TestRestoreCancelRefusedAfterRightRevoked keeps the worker before the swap
// so a refusal cannot be mistaken for a restore that ended before the cancel.
func TestRestoreCancelRefusedAfterRightRevoked(t *testing.T) {
	t.Parallel()

	stores := openBackupDeps(t)
	source := newBackupFixture(t, stores, stores.registry, nil)
	backupID := startBackup(t, source.handler)
	pollBackupSucceeded(t, source.handler, backupID)

	target := &gatedRestoreTarget{
		inner: stores.target, gate: make(chan struct{}), reached: make(chan struct{}), reads: atomic.Int32{},
	}
	deny := map[identity.Action]bool{}
	fix := newRestoreFixtureWorkers(t, stores, target, nil, restoreFixtureOptions{
		workers: nil, authz: selectiveAuthorizer{deny: deny},
		maint: nil,
	})
	release := sync.OnceFunc(func() { close(target.gate) })
	t.Cleanup(release)

	doc := startRestore(t, fix.handler, `{"backupID":"`+backupID+`"}`)
	id, err := backup.ParseRestoreID(doc.ID)
	if err != nil {
		t.Fatal(err)
	}

	waitForRestoreRead(t, target)

	before, err := fix.restores.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}

	deny[identity.ActionServerRestore] = true
	status, body := serveRestore(t, fix.handler, http.MethodPost, cancelPath(doc.ID), "")
	if status != http.StatusForbidden {
		t.Fatalf("cancel after revocation = %d, want 403 (%s)", status, body)
	}

	errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, status, []byte(body), errcodetest.Want{
		Code: errcode.AccessDenied, Args: nil, RequestBody: nil,
	})

	after, err := fix.restores.Get(t.Context(), id)
	if err != nil || after != before {
		t.Fatalf("restore changed on refusal: before %+v, after %+v, error %v", before, after, err)
	}

	if got := cancelEntries(t, fix, doc.ID, audit.OutcomeSuccess); got != 0 {
		t.Fatalf("successful cancellations = %d, want none", got)
	}

	checkOneDenial(t, fix.audit)

	delete(deny, identity.ActionServerRestore)
	release()
	waitRestoreState(t, fix.handler, doc.ID, "succeeded")
}

// TestRestoreStartRefusedAfterRightRevoked proves that a start reads the right
// at each request: the same caller starts one restore, loses the right, and
// the next start answers 403, stores no row and writes one denied entry.
func TestRestoreStartRefusedAfterRightRevoked(t *testing.T) {
	t.Parallel()

	const request = `{"backupID":"bkp-missing000000000001"}`

	stores := openBackupDeps(t)
	deny := map[identity.Action]bool{}
	fix := newRestoreFixtureWorkers(t, stores, stores.target, nil, restoreFixtureOptions{
		workers: nil, authz: selectiveAuthorizer{deny: deny},
		maint: nil,
	})

	first := startRestore(t, fix.handler, request)
	waitRestoreState(t, fix.handler, first.ID, "failed")

	deny[identity.ActionServerRestore] = true

	status, body := serveRestore(t, fix.handler, http.MethodPost, "/api/dustpan/v1/restores", request)
	if status != http.StatusForbidden {
		t.Fatalf("start after revocation = %d, want 403 (%s)", status, body)
	}

	errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, status, []byte(body), errcodetest.Want{
		Code: errcode.AccessDenied, Args: nil, RequestBody: nil,
	})

	rows, err := fix.restores.List(t.Context())
	if err != nil || len(rows) != 1 || rows[0].ID.String() != first.ID {
		t.Fatalf("restores after the refused start = %+v, err %v, want only %s", rows, err, first.ID)
	}

	checkOneDenial(t, fix.audit)
}

// checkOneDenial proves that a holds one denied entry of the restore action on
// the installation.
func checkOneDenial(t *testing.T, a *testAudit) {
	t.Helper()

	var denied []audit.Entry

	refusals := restoreRefusals(a)
	for i := range refusals {
		if refusals[i].Outcome == audit.OutcomeDenied {
			denied = append(denied, refusals[i])
		}
	}

	if len(denied) != 1 || denied[0].Namespace != audit.ServerScope || denied[0].Subject == "" {
		t.Fatalf("denied restore entries = %+v, want one that names the caller", denied)
	}
}

func waitForRestoreRead(t *testing.T, target *gatedRestoreTarget) {
	t.Helper()

	ctx, cancel := pollContext(t)
	defer cancel()

	select {
	case <-ctx.Done():
		t.Fatal("restore worker did not reach the gated read")
	case <-target.reached:
	}
}
