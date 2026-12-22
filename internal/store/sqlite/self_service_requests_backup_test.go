package sqlite_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/selfservice/selfservicetest/requesttest"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/blob/fs"
)

// TestSelfServiceRequestsBackupRestore proves that a backup and a restore keep
// a request and its revision, and that the restored request takes a write with
// the fence of the restored namespace.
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

	// The restore fences every namespace.
	restored, err := dest.store.GetNamespace(t.Context(), requesttest.Ours)
	if err != nil {
		t.Fatalf("get the namespace after the restore: %v", err)
	}

	requesttest.CheckRestored(t, dest.store.SelfServiceRequests(nil), &before, restored.Fence())
}

// TestSelfServiceRequestsRestoreInFlight restores a backup into the database
// that it comes from. The durable operations stay, so the restored requests
// meet operations that ended after the backup.
func TestSelfServiceRequestsRestoreInFlight(t *testing.T) {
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

	rig := newQuotaBackupRig(t, target)

	fence, err := (quotaDomain{t: t, s: rig.store.Store}).CreateNamespace(t.Context(), requesttest.Ours)
	if err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	store := rig.store.SelfServiceRequests(nil)
	requesttest.Publish(t, rig.store.SelfServiceBlueprints(), fence)
	before := requesttest.SeedInFlight(t, store, fence)

	backupID := backup.ID(ident.NewID("bkp-"))
	if _, runErr := rig.backups.Run(t.Context(), backupID); runErr != nil {
		t.Fatalf("run backup: %v", runErr)
	}

	before.WorkAfterBackup(t, store, rig.store.DurableOperationsPort(), fence)

	restoreID := backup.RestoreID(ident.NewID("rst-"))
	req := backup.RestoreRequest{
		BackupID: backupID, PreBackupID: "", CheckOnly: false, Force: false, RequestedBy: "tester",
		KeepAccessTables: false,
	}

	if startErr := rig.restores.Start(t.Context(), restoreID, req); startErr != nil {
		t.Fatalf("start restore: %v", startErr)
	}

	waitQuotaRestore(t, rig.restores, restoreID)

	restored, err := rig.store.GetNamespace(t.Context(), requesttest.Ours)
	if err != nil {
		t.Fatalf("get the namespace after the restore: %v", err)
	}

	before.CheckRestored(t, store, restored.Fence())
}
