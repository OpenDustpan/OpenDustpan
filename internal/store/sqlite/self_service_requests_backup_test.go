package sqlite_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/selfservice/selfservicetest/requesttest"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/blob/fs"
)

// TestSelfServiceRequestsBackupRestore proves that a backup and a restore keep
// a request and its revision in another database, and end the revision.
func TestSelfServiceRequestsBackupRestore(t *testing.T) {
	t.Parallel()

	target, err := fs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open backup target: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := target.Close(); closeErr != nil {
			t.Errorf("close backup target: %v", closeErr)
		}
	})

	source := newQuotaBackupRig(t, target)
	fence := quotaFence(t, source.store.Store, requesttest.Ours)
	requesttest.Publish(t, source.store.SelfServiceBlueprints(), fence)
	before := requesttest.Seed(t, source.store.SelfServiceRequests(nil), fence)

	backupID := backup.ID(ident.NewID("bkp-"))
	if _, runErr := source.backups.Run(t.Context(), backupID); runErr != nil {
		t.Fatalf("run backup: %v", runErr)
	}

	dest := newQuotaBackupRig(t, target)
	restoreID := backup.RestoreID(ident.NewID("rst-"))
	req := backup.RestoreRequest{
		BackupID: backupID, PreBackupID: "", CheckOnly: false, Force: false, RequestedBy: "tester",
		KeepAccessTables: false,
	}

	if startErr := dest.restores.Start(t.Context(), restoreID, req); startErr != nil {
		t.Fatalf("start restore: %v", startErr)
	}

	waitQuotaRestore(t, dest.restores, restoreID)

	requesttest.CheckRestored(t, dest.store.SelfServiceRequests(nil), &before)
}

// TestSelfServiceRequestsRestoreInFlight restores a backup into the database
// that it comes from, with a revision in each state in flight. The durable
// operations stay, and each one of the time after the backup ended. It
// does so for each kind of restore: one that takes the access tables of the
// backup, and one that keeps the live access tables.
func TestSelfServiceRequestsRestoreInFlight(t *testing.T) {
	t.Parallel()

	for name, keepAccess := range map[string]bool{
		"with the access tables of the backup": false,
		"with the live access tables":          true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			restoreInFlight(t, keepAccess)
		})
	}
}

// restoreInFlight makes one restore of TestSelfServiceRequestsRestoreInFlight.
// keepAccess says if the restore keeps the live access tables.
func restoreInFlight(t *testing.T, keepAccess bool) {
	t.Helper()

	target, err := fs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open backup target: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := target.Close(); closeErr != nil {
			t.Errorf("close backup target: %v", closeErr)
		}
	})

	rig := newQuotaBackupRig(t, target)

	fence, err := (quotaDomain{t: t, s: rig.store.Store}).CreateNamespace(t.Context(), requesttest.Ours)
	if err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	store := rig.store.SelfServiceRequests(nil)
	requesttest.Publish(t, rig.store.SelfServiceBlueprints(), fence)
	domain := requestDomain{blueprintDomain{t: t, s: rig.store.Store}}

	unit, err := domain.CreateUnit(t.Context(), fence, "opentofu", requesttest.UnitName)
	if err != nil {
		t.Fatalf("create the unit: %v", err)
	}

	live := requesttest.Live{
		Store: store, Ops: rig.store.DurableOperationsPort(), Quota: rig.store.QuotaCounter(),
		Entries: domain.AuditEntries, Unit: unit, Fence: fence,
	}
	before := requesttest.SeedInFlight(t, &live)

	backupID := backup.ID(ident.NewID("bkp-"))
	if _, runErr := rig.backups.Run(t.Context(), backupID); runErr != nil {
		t.Fatalf("run backup: %v", runErr)
	}

	before.WorkAfterBackup(t, &live)

	restoreID := backup.RestoreID(ident.NewID("rst-"))
	req := backup.RestoreRequest{
		BackupID: backupID, PreBackupID: "", CheckOnly: false, Force: false, RequestedBy: "tester",
		KeepAccessTables: keepAccess,
	}

	if startErr := rig.restores.Start(t.Context(), restoreID, req); startErr != nil {
		t.Fatalf("start restore: %v", startErr)
	}

	waitQuotaRestore(t, rig.restores, restoreID)

	restored, err := rig.store.GetNamespace(t.Context(), requesttest.Ours)
	if err != nil {
		t.Fatalf("get the namespace after the restore: %v", err)
	}

	live.Fence = restored.Fence()
	before.CheckRestored(t, &live, restoreID.String())
}
