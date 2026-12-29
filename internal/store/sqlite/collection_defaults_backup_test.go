package sqlite_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

// TestCollectionDefaultsBackupRestore proves that a backup and a restore keep the unit
// defaults of a collection, with the version and the time of the write.
func TestCollectionDefaultsBackupRestore(t *testing.T) {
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

	rig := func() *quotaBackupRig { return newQuotaBackupRig(t, target) }
	source := rig()
	fence := ensureNamespace(t, source.store.Store, "acme")
	c := makeSettingsCollection(t, source.store.Store, "acme", "payments")

	written, err := source.store.UnitSettings().SetCollectionDefaults(t.Context(), &unitsettings.CollectionDefaults{
		Collection: c, ApplyTiming: unitsettings.ApplyPostMerge, ForbidTimingOverride: true, Version: 0,
		UpdatedAt: time.Time{},
	}, 0, fence, settingsEntry("acme"))
	if err != nil {
		t.Fatalf("SetCollectionDefaults: %v", err)
	}

	backupID := backup.ID(ident.NewID("bkp-"))
	if _, err = source.backups.Run(t.Context(), backupID); err != nil {
		t.Fatalf("run backup: %v", err)
	}

	dest := rig()
	restoreID := backup.RestoreID(ident.NewID("rst-"))
	req := backup.RestoreRequest{
		BackupID: backupID, PreBackupID: "", CheckOnly: false, Force: false, RequestedBy: "tester",
		KeepAccessTables: false,
	}

	if err = dest.restores.Start(t.Context(), restoreID, req); err != nil {
		t.Fatalf("start restore: %v", err)
	}

	waitQuotaRestore(t, dest.restores, restoreID)

	got, err := dest.store.UnitSettings().CollectionLevels(t.Context(), c)
	if err != nil || got.Collection != written.Collection || !got.Collection.ForbidTimingOverride {
		t.Fatalf("CollectionLevels after the restore = %+v, %v, want %+v", got.Collection, err, written.Collection)
	}
}
