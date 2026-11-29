package sqlite_test

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestRestoreOfAHostileTOTPFactorRowRecordsTheRefusal backs up a TOTP factor
// row with a last step far above the cap of the restore, which no CHECK clause
// of the table refuses. A restore must refuse the backup with ErrCorrupt, keep
// the cause in the restore record, and write one audit entry with the outcome
// failure in the scope @server. The test fails when the restore writes no
// entry for the refusal. The same factor with the last step 0 restores, so the
// refusal comes from the value of the last step and from no other row.
func TestRestoreOfAHostileTOTPFactorRowRecordsTheRefusal(t *testing.T) {
	t.Parallel()

	t.Run("a last step of 0 restores", func(t *testing.T) {
		t.Parallel()

		id, restores, _ := backupTOTPFactor(t, 0)

		restoreID := backup.MintRestoreID()
		req := backup.RestoreRequest{
			BackupID: id, PreBackupID: "", CheckOnly: false, Force: false, RequestedBy: "tester",
			KeepAccessTables: false,
		}

		if err := restores.Start(t.Context(), restoreID, req); err != nil {
			t.Fatalf("start restore: %v", err)
		}

		unmanagedDriveRestore(t, restores, restoreID)
	})

	t.Run("a last step above the cap is refused with an entry", func(t *testing.T) {
		t.Parallel()

		id, restores, dest := backupTOTPFactor(t, int64(1)<<62)
		checkRefusedRestore(t, restores, dest, id)
	})
}

// backupTOTPFactor backs up a store that holds the person prn-1 with the
// active factor tot-1 at the last step lastStep. It returns the backup ID, and
// a restore service over an empty store, with that store.
func backupTOTPFactor(t *testing.T, lastStep int64) (backup.ID, *backup.RestoreService, *backupStore) {
	t.Helper()

	blobs := openUnmanagedBlobs(t)
	source := openUnmanagedBackupStore(t)
	seedTOTPFactorAtStep(t, source, lastStep)

	backups, _ := unmanagedBackupServices(t, source, blobs.live, blobs.target)

	id := backup.ID(ident.NewID("bkp-"))
	if _, err := backups.Run(t.Context(), id); err != nil {
		t.Fatalf("run backup %s: %v", id, err)
	}

	dest := openUnmanagedBackupStore(t)
	_, restores := unmanagedBackupServices(t, dest, blobs.live, blobs.target)

	return id, restores, dest
}

// checkRefusedRestore runs a restore of id that must fail with ErrCorrupt, and
// checks that dest holds one restore entry with the outcome failure for it.
func checkRefusedRestore(t *testing.T, restores *backup.RestoreService, dest *backupStore, id backup.ID) {
	t.Helper()

	row := failedRestore(t, restores, id, false)
	if !strings.Contains(row.Error, backup.ErrCorrupt.Error()) {
		t.Fatalf("restore error = %q, want ErrCorrupt", row.Error)
	}

	listing, err := dest.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the entries: %v", err)
	}

	failures := 0

	for i := range listing.Entries {
		e := listing.Entries[i]
		if e.Action == string(identity.ActionServerRestore) && e.Outcome == audit.OutcomeFailure &&
			strings.Contains(e.Object, row.ID.String()) {
			failures++
		}
	}

	if failures != 1 {
		t.Fatalf("restore entries with the outcome failure = %d, want 1", failures)
	}
}

// seedTOTPFactorAtStep makes the person prn-1 with the active factor tot-1 in
// st, and then sets its last step to lastStep through a second handle, as a
// damaged database can hold it.
func seedTOTPFactorAtStep(t *testing.T, st *backupStore, lastStep int64) {
	t.Helper()

	now := time.Date(2026, time.November, 25, 9, 0, 0, 0, time.UTC)
	p := principal.Principal{
		CreatedAt: now, UpdatedAt: now, DisabledAt: time.Time{}, ID: "prn-1", Subject: "subject-prn-1",
		DisplayName: "Name of prn-1", Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "",
		GroupCount: 0, BreakGlass: false,
	}

	if err := st.CreatePrincipal(t.Context(), p, mfaEntry("person:create", principal.Ref("prn-1"))); err != nil {
		t.Fatalf("create person: %v", err)
	}

	f := stepup.TOTP{
		ID: "tot-1", PersonID: "prn-1", Sealed: []byte("sealed"), Pending: true, PendingUntil: now.Add(time.Hour),
		LastStep: 0, Failures: 0, LockedUntil: time.Time{}, Disabled: false,
		SignInFailures: 0, SignInLockedUntil: time.Time{},
	}

	if err := st.EnrollTOTP(t.Context(), f, mfaEntry("person:enroll-totp", "totp:tot-1")); err != nil {
		t.Fatalf("enroll: %v", err)
	}

	confirm := mfaEntry("person:confirm-totp", "totp:tot-1")
	if err := st.ConfirmTOTP(t.Context(), "prn-1", "tot-1", now, confirm); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	conn, err := sql.Open("sqlite", "file:"+st.path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close the second handle: %v", closeErr)
		}
	}()

	_, err = conn.ExecContext(t.Context(), "UPDATE mfa_totp_factors SET last_step = ? WHERE id = 'tot-1'", lastStep)
	if err != nil {
		t.Fatalf("set the last step: %v", err)
	}
}
