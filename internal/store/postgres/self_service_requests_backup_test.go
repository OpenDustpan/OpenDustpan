package postgres_test

import (
	"os"
	"testing"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/selfservice/selfservicetest/requesttest"
	"opendustpan.org/opendustpan/pkg/backup"
)

// TestSelfServiceRequestsBackupRestore proves that a backup and a restore keep
// a request and its revision in another database, and end the revision.
func TestSelfServiceRequestsBackupRestore(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL restore of self-service requests", envURL)
	}

	targetPath := t.TempDir()
	source := newQuotaBackupRig(t, base, targetPath)
	fence := quotaBackupFence(t, source.store, requesttest.Ours)
	requesttest.Publish(t, source.store.SelfServiceBlueprints(), fence)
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

	requesttest.CheckRestored(t, dest.store.SelfServiceRequests(nil), &before)
}

// TestSelfServiceRequestsRestoreInFlight restores a backup into the database
// that it comes from, with a revision in each state in flight. The durable
// operations stay, and each one of the time after the backup ended. It
// does so for each kind of restore: one that takes the access tables of the
// backup, and one that keeps the live access tables.
func TestSelfServiceRequestsRestoreInFlight(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL restore of self-service requests", envURL)
	}

	for name, keepAccess := range map[string]bool{
		"with the access tables of the backup": false,
		"with the live access tables":          true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			restoreInFlight(t, base, keepAccess)
		})
	}
}

// restoreInFlight makes one restore of TestSelfServiceRequestsRestoreInFlight.
// keepAccess says if the restore keeps the live access tables.
func restoreInFlight(t *testing.T, base string, keepAccess bool) {
	t.Helper()

	rig := newQuotaBackupRig(t, base, t.TempDir())
	fence := quotaBackupFence(t, rig.store, requesttest.Ours)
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

	waitRestoreSucceeded(t, rig.restores, restoreID)

	restored, err := rig.store.GetNamespace(t.Context(), requesttest.Ours)
	if err != nil {
		t.Fatalf("get the namespace after the restore: %v", err)
	}

	live.Fence = restored.Fence()
	before.CheckRestored(t, &live, restoreID.String())
}
