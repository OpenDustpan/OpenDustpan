package postgres_test

import (
	"os"
	"testing"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/selfservice/selfservicetest/requesttest"
	"opendustpan.org/opendustpan/pkg/backup"
)

// TestSelfServiceRequestsBackupRestore proves that a backup and a restore keep
// a request and its revision, and that the restored request takes a write with
// the fence of the restored namespace.
func TestSelfServiceRequestsBackupRestore(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL restore of self-service requests", envURL)
	}

	targetPath := t.TempDir()
	source := newQuotaBackupRig(t, base, targetPath)
	fence := quotaBackupFence(t, source.store, requesttest.Ours)
	before := requesttest.Seed(t, source.store.SelfServiceRequests(nil), fence)

	backupID := backup.ID(ident.NewID("bkp-"))
	if _, err := source.backups.Run(t.Context(), backupID); err != nil {
		t.Fatalf("run backup: %v", err)
	}

	dest := newQuotaBackupRig(t, base, targetPath)
	restoreID := backup.RestoreID(ident.NewID("rst-"))
	req := backup.RestoreRequest{
		BackupID: backupID, PreBackupID: "", CheckOnly: false, Force: false, RequestedBy: "tester",
		KeepAccessTables: false,
	}

	if err := dest.restores.Start(t.Context(), restoreID, req); err != nil {
		t.Fatalf("start restore: %v", err)
	}

	waitRestoreSucceeded(t, dest.restores, restoreID)

	// The restore fences every namespace.
	restored, err := dest.store.GetNamespace(t.Context(), requesttest.Ours)
	if err != nil {
		t.Fatalf("get the namespace after the restore: %v", err)
	}

	requesttest.CheckRestored(t, dest.store.SelfServiceRequests(nil), &before, restored.Fence())
}
