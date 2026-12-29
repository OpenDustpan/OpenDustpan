package storetest

import (
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// seededJobs is the number of jobs that seedStoredBlobs makes: one has the
// stored plan and one has the stored log.
const seededJobs = 2

// artifactTables are the tables whose rows a restore of a left out job must keep.
func artifactTables() []string { return []string{"jobs", "job_plans", "job_logs"} }

// testDamagedJobArtifactBackup proves that the rows that name a damaged job, its
// plan or its log, go through a backup and a restore. It damages each seeded job
// in turn, so that one run has the plan and one run has the log.
func testDamagedJobArtifactBackup(t *testing.T, newRig StoredBlobBackupFactory) {
	t.Helper()

	for bad := range seededJobs {
		t.Run("job "+string(rune('0'+bad)), func(t *testing.T) {
			t.Parallel()
			testOneDamagedJobArtifact(t, newRig, bad)
		})
	}
}

// testOneDamagedJobArtifact damages the seeded job at the index bad. A backup before
// the cancel is refused, and a backup after it restores.
func testOneDamagedJobArtifact(t *testing.T, newRig StoredBlobBackupFactory, bad int) {
	t.Helper()

	ctx := t.Context()
	in := newStoredBlobInput(t)
	source := newRig(t, in)
	seed := seedStoredBlobs(t, source, in.Key)
	jobs := source.Recorder.Jobs

	page, err := jobs.List(ctx, namespaceJobs(seed.namespace.Name))
	if err != nil || len(page.Jobs) != seededJobs {
		t.Fatalf("List = %d jobs with %v, want %d", len(page.Jobs), err, seededJobs)
	}

	badID, goodID := page.Jobs[bad].ID, page.Jobs[seededJobs-1-bad].ID
	if err = source.Recorder.Domain.DamageJobBody(ctx, badID); err != nil {
		t.Fatalf("damage the job: %v", err)
	}

	if _, err = source.Backups.Check(ctx, runStoredBackup(t, source)); !errors.Is(err, backup.ErrCorrupt) {
		t.Fatalf("check with a damaged job that did not end = %v, want ErrCorrupt", err)
	}

	if _, err = jobs.CancelDamaged(ctx, badID, seed.namespace.Fence(), nil); err != nil {
		t.Fatalf("cancel the damaged job: %v", err)
	}

	id := runStoredBackup(t, source)

	left, err := source.Backups.Check(ctx, id)
	if err != nil || left.Count != 1 || len(left.Jobs) != 1 || left.Jobs[0].ID != string(badID) ||
		left.Jobs[0].State != string(job.StateFailed) {
		t.Fatalf("check after the cancel = %+v with %v, want the damaged job %s in the failed state", left, err, badID)
	}

	dest := newRig(t, in)
	restoreID := backup.RestoreID(ident.NewID("rst-"))

	if err = dest.Restores.Start(ctx, restoreID, restoreRequest(id)); err != nil {
		t.Fatalf("start restore: %v", err)
	}

	waitItemKeyRestore(t, dest.Restores, restoreID)
	checkRestoredJobs(t, dest, seed.namespace.Name, goodID, badID)
	checkArtifactRows(t, source, id, dest)
}

// checkRestoredJobs checks that rig reads the job good, and lists the job bad as damaged.
func checkRestoredJobs(t *testing.T, rig *StoredBlobBackupRig, ns namespace.Name, good, bad job.ID) {
	t.Helper()

	if _, err := rig.Recorder.Jobs.Get(t.Context(), good); err != nil {
		t.Fatalf("Get of the job that is not damaged = %v", err)
	}

	page, err := rig.Recorder.Jobs.List(t.Context(), namespaceJobs(ns))
	if err != nil || len(page.Jobs) != 1 || len(page.Damaged) != 1 || page.Damaged[0].ID != bad {
		t.Fatalf("List after the restore = %d jobs, damaged %+v with %v; want 1 job and the damaged %s",
			len(page.Jobs), page.Damaged, err, bad)
	}
}

// checkArtifactRows checks that a backup of dest has as many rows of the jobs, the plans
// and the logs as the backup id of source.
func checkArtifactRows(t *testing.T, source *StoredBlobBackupRig, id backup.ID, dest *StoredBlobBackupRig) {
	t.Helper()

	want, err := source.Backups.ReadManifest(t.Context(), id)
	if err != nil {
		t.Fatalf("read the manifest of the source: %v", err)
	}

	got, err := dest.Backups.ReadManifest(t.Context(), runStoredBackup(t, dest))
	if err != nil {
		t.Fatalf("read the manifest of the restored server: %v", err)
	}

	for _, table := range artifactTables() {
		if want.RowCounts[table] == 0 || got.RowCounts[table] != want.RowCounts[table] {
			t.Errorf("%s has %d rows after the restore, want %d and not 0",
				table, got.RowCounts[table], want.RowCounts[table])
		}
	}
}

// runStoredBackup makes one backup of rig and returns its ID.
func runStoredBackup(t *testing.T, rig *StoredBlobBackupRig) backup.ID {
	t.Helper()

	id := backup.ID(ident.NewID("bkp-"))
	if _, err := rig.Backups.Run(t.Context(), id); err != nil {
		t.Fatalf("run backup: %v", err)
	}

	return id
}

// namespaceJobs returns the filter of each job of ns.
func namespaceJobs(ns namespace.Name) job.Filter {
	return job.Filter{
		Namespace: ns, UnitID: "", States: slices.Clone(job.States()), Limit: 0, After: "",
		StateChangedBefore: time.Time{}, StateChangedAfter: time.Time{},
	}
}
