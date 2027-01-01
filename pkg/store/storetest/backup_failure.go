package storetest

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/blob/blobfault"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/audit/audittest"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
)

// failedEntriesOf returns the audit entries of the backup id in the log of the
// installation.
func failedEntriesOf(t *testing.T, s BackupStore, id backup.ID) []audit.Entry {
	t.Helper()

	var found []audit.Entry

	entries := audittest.All(t, s, audit.ServerScope)
	for i := range entries {
		if entries[i].Object == "backup "+id.String() {
			found = append(found, entries[i])
		}
	}

	return found
}

// failureTime chooses a time after the last entry. The audit chain moves
// an earlier time forward to the time of its predecessor.
func failureTime(t *testing.T, s BackupStore) time.Time {
	t.Helper()
	at := now()
	entries := audittest.All(t, s, audit.ServerScope)
	for i := range entries {
		if entries[i].At.After(at) {
			at = entries[i].At
		}
	}
	return at.Add(time.Hour)
}

// requireFailedEntry fails unless the backup id has exactly one audit entry,
// which is the entry of a failed backup with the cause of failure.
func requireFailedEntry(t *testing.T, s BackupStore, id backup.ID, at time.Time, failure backup.Failure) {
	t.Helper()

	found := failedEntriesOf(t, s, id)
	if len(found) != 1 {
		t.Fatalf("audit entries of the failed backup %s = %d, want 1", id, len(found))
	}

	got, want := found[0], backup.FailedEntry(id, at, failure)
	if got.Outcome != audit.OutcomeFailure || got.Reason != want.Reason || got.Action != want.Action ||
		got.Subject != want.Subject || !got.At.Equal(want.At) {
		t.Fatalf("audit entry of the failed backup = %+v, want %+v", got, want)
	}
}

// requireNoFailedEntry fails when the backup id has an audit entry of its end.
func requireNoFailedEntry(t *testing.T, s BackupStore, id backup.ID, what string) {
	t.Helper()

	if found := failedEntriesOf(t, s, id); len(found) != 0 {
		t.Fatalf("audit entries after %s = %d, want 0", what, len(found))
	}
}

// testBackupFailedEntry ends one backup as failed and one as good: only the
// failed one has an audit entry, and it has one.
func testBackupFailedEntry(t *testing.T, newStore BackupFactory) {
	t.Helper()

	s := newStore(t)
	at := failureTime(t, s)

	bad := newBackupRecord(backup.ID(ident.NewID("bkp-")), now())
	claim := startBackupWithClaim(t, s, bad)
	mustFinishClaimed(t, s, claim, backupFinish{ID: bad.ID, State: backup.StateFailed, EndedAt: at, Attempt: ""})
	requireFailedEntry(t, s, bad.ID, at, backup.StoppedFailure())

	// The same end again is refused and adds no entry.
	_, err := s.FinishBackup(t.Context(), claim.Step(backup.StepFinish), bad.ID, failedEnd(at))
	if !errors.Is(err, durable.ErrStepDone) {
		t.Fatalf("finish with a recorded step: err = %v, want durable.ErrStepDone", err)
	}

	requireFailedEntry(t, s, bad.ID, at, backup.StoppedFailure())

	good := newBackupRecord(backup.ID(ident.NewID("bkp-")), at)
	mustFinishClaimed(t, s, startBackupWithClaim(t, s, good), backupFinish{
		ID: good.ID, State: backup.StateSucceeded, EndedAt: at.Add(time.Hour), Attempt: "",
	})
	requireNoFailedEntry(t, s, good.ID, "a good backup")
}

// testBackupRefusedEndNoEntry refuses a failed end with a stale claim: the row
// keeps running and the audit log has no entry of an end that did not happen.
func testBackupRefusedEndNoEntry(t *testing.T, newStore BackupFactory) {
	t.Helper()

	s := newStore(t)
	r := newBackupRecord(backup.ID(ident.NewID("bkp-")), now())
	stale := startBackupWithClaim(t, s, r)
	live := takeOverBackup(t, s, r.ID, stale, "second")

	_, err := s.FinishBackup(t.Context(), stale.Step(backup.StepFinish), r.ID, failedEnd(now()))
	if !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("failed end with a stale claim: err = %v, want durable.ErrClaimLost", err)
	}

	requireStillRunning(t, s, r.ID, live)
	requireNoFailedEntry(t, s, r.ID, "a refused end")
}

// testBackupEndedEntry marks failed the row of an operation that ended with a
// text of a driver. The entry has the cause stopped, a second call adds no
// entry, and neither the row nor the entry holds the text of the driver.
func testBackupEndedEntry(t *testing.T, newStore BackupFactory) {
	t.Helper()

	const driverText = "dial tcp 192.0.2.7:5432: connection refused"

	s := newStore(t)
	at := failureTime(t, s)
	r := newBackupRecord(backup.ID(ident.NewID("bkp-")), now())
	failBackupOperation(t, s, startBackupWithClaim(t, s, r), driverText)

	for call := range 2 {
		ids, err := s.FailEndedBackups(t.Context(), at)
		if err != nil {
			t.Fatalf("fail ended backups: %v", err)
		}

		if call == 0 && (len(ids) != 1 || ids[0] != r.ID) {
			t.Fatalf("failed backups = %v, want %s", ids, r.ID)
		}

		if call == 1 && len(ids) != 0 {
			t.Fatalf("failed backups of the second call = %v, want none", ids)
		}

		requireFailedEntry(t, s, r.ID, at, backup.StoppedFailure())
	}

	requireNoDriverText(t, s, r.ID)
}

// requireNoDriverText fails when the backup id or an entry of its failed end
// holds the address of the driver.
func requireNoDriverText(t *testing.T, s BackupStore, id backup.ID) {
	t.Helper()

	found := failedEntriesOf(t, s, id)
	for i := range found {
		for _, text := range []string{mustGetBackup(t, s, id).Error, found[i].Object, found[i].Reason} {
			if strings.Contains(text, "192.0.2.7") {
				t.Fatalf("text %q holds the text of the driver", text)
			}
		}
	}
}

// testBackupAfterFailed starts a backup after a failed one, with no action of a
// person between them, and ends it as good.
func testBackupAfterFailed(t *testing.T, newStore BackupFactory) {
	t.Helper()

	s := newStore(t)

	for i, state := range []backup.State{backup.StateFailed, backup.StateSucceeded} {
		at := now().Add(time.Duration(i) * time.Hour)
		r := newBackupRecord(backup.ID(ident.NewID("bkp-")), at)

		mustFinishClaimed(t, s, startBackupWithClaim(t, s, r), backupFinish{
			ID: r.ID, State: state, EndedAt: at.Add(time.Minute), Attempt: "",
		})
	}
}

// testLastGoodBackup reads the last good backup with no backup, a failed one,
// good ones that end in another order than their IDs, and a running one.
func testLastGoodBackup(t *testing.T, newStore BackupFactory) {
	t.Helper()

	s := newStore(t)

	want := func(what string, at time.Time) {
		t.Helper()

		got, err := s.LastGoodBackup(t.Context())
		if err != nil || !got.Equal(at) {
			t.Fatalf("last good backup with %s = %v, %v, want %v", what, got, err, at)
		}
	}

	end := func(state backup.State, at time.Time) {
		t.Helper()

		r := newBackupRecord(backup.ID(ident.NewID("bkp-")), now())
		mustFinishClaimed(t, s, startBackupWithClaim(t, s, r), backupFinish{
			ID: r.ID, State: state, EndedAt: at, Attempt: "",
		})
	}

	newest := now().Add(3 * time.Hour)

	want("no backup", time.Time{})
	end(backup.StateFailed, now().Add(time.Hour))
	want("a failed backup only", time.Time{})
	end(backup.StateSucceeded, newest)
	want("a good backup", newest)
	end(backup.StateSucceeded, now().Add(2*time.Hour))
	want("a good backup that ended before it", newest)
	end(backup.StateFailed, now().Add(5*time.Hour))
	want("a later failed backup", newest)
	// A restore can stop before it links the backup to the restore row.
	// The operation still identifies its owner.
	pre := newBackupRecord(backup.ID(ident.NewID("bkp-")), now())
	req := backupStartRequest(pre.ID)
	req.Input = []byte(fmt.Sprintf(`{"id":%q,"recordDamaged":true,"restore":%q}`, pre.ID, ident.NewID("rst-")))
	if err := s.StartBackup(t.Context(), pre, req); err != nil {
		t.Fatal(err)
	}
	claim := claimBackupOperation(t, s, pre.ID, "test", backupLongLease)
	mustFinishClaimed(
		t,
		s,
		claim,
		backupFinish{ID: pre.ID, State: backup.StateSucceeded, EndedAt: newest.Add(time.Hour), Attempt: ""},
	)
	want("a restore that stopped before applying", newest)
	mustStartBackup(t, s, newBackupRecord(backup.ID(ident.NewID("bkp-")), now().Add(6*time.Hour)))
	want("a running backup", newest)
}

// testLastGoodBackupBeforeRestore proves that the backup which a restore started
// does not count: else a restore hides that the schedule of the backups stopped.
func testLastGoodBackupBeforeRestore(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	scheduled, before := now().Add(time.Hour), now().Add(3*time.Hour)

	ids := make([]backup.ID, 0, 2)

	for _, at := range []time.Time{scheduled, before} {
		r := newBackupRecord(backup.ID(ident.NewID("bkp-")), at.Add(-time.Minute))
		mustFinishClaimed(t, s, startBackupWithClaim(t, s, r), backupFinish{
			ID: r.ID, State: backup.StateSucceeded, EndedAt: at, Attempt: "",
		})

		ids = append(ids, r.ID)
	}

	restore := mustCreateRestore(t, s, newRestoreRecord(backup.RestoreID(ident.NewID("rst-")), ids[0], before))
	mustMarkApplying(t, s, restore.ID, ids[1])

	got, err := s.LastGoodBackup(t.Context())
	if err != nil || !got.Equal(scheduled) {
		t.Fatalf("last good backup = %v, %v, want %v", got, err, scheduled)
	}
}

// mustLastGoodBackup returns the time of the last good backup of s.
func mustLastGoodBackup(t *testing.T, s backup.Registry) time.Time {
	t.Helper()

	at, err := s.LastGoodBackup(t.Context())
	if err != nil {
		t.Fatalf("read the last good backup: %v", err)
	}

	return at
}

// errTargetDriver is the error of a backup target, with an address that no text
// for a person can hold.
var errTargetDriver = errors.New("dial tcp 192.0.2.7:443: connection refused")

// testPreBackupFails stops a restore at its backup of the live data. The row of
// the restore names the step, gives the cause and says that the live data did
// not change, and each table of the live data is equal to the table from before.
func testPreBackupFails(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)

	broken, err := blobfault.New(r.target, blobfault.Fault{
		Method: "Put", Call: 0, Kind: blobfault.KindFail, Err: errTargetDriver, Delay: 0,
	})
	if err != nil {
		t.Fatalf("broken target: %v", err)
	}

	r.backups = r.backupService(t, broken)

	tables := slices.DeleteFunc(backup.TablesCopy(), func(table string) bool {
		return slices.Contains(auditTables(), table)
	})
	before := dumpTables(t, r.st, tables)

	a := r.service(t, workerService{
		owner: "instance-a", ops: nil, live: nil, maint: nil, blobs: nil, lockWait: 0, afterApply: nil,
	})
	id := r.start(t, a, false, false)
	row := r.driveToEnd(t, a, id)

	const unchanged = "The live data did not change."
	if row.State != backup.RestoreFailed || !strings.Contains(row.Error, "to the target") ||
		!strings.HasPrefix(row.Error, backup.ErrPreBackupFailed.Error()+": ") ||
		!strings.HasSuffix(row.Error, unchanged) ||
		strings.Contains(row.Error, "192.0.2.7") {
		t.Errorf("restore = %s with %q, want failed with the step, the cause and %q", row.State, row.Error, unchanged)
	}

	if row.DevReport == nil || row.DevReport.ErrorCode != backup.CodePreBackupFailed {
		t.Errorf("report of the restore = %+v, want the code %s", row.DevReport, backup.CodePreBackupFailed)
	}

	for table, rows := range dumpTables(t, r.st, tables) {
		if !slices.Equal(rows, before[table]) {
			t.Errorf("table %s changed: %q, want %q", table, rows, before[table])
		}
	}

	endAuditWant{
		outcome: audit.OutcomeFailure,
		has:     "failed before the swap. The live state, history and access tables did not change.",
		hasNot:  "replaced",
	}.check(t, r.restoreEntryOf(t, id))
}
