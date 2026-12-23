package storetest

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// DamagedJobRow is one row that a case writes to the jobs table with a direct
// statement: no port writes a body that the server cannot read.
type DamagedJobRow struct {
	ID        string
	Namespace namespace.ID
	Unit      string
	State     job.State
	Body      string
	Seq       int64
	CreatedMs int64
	// ChangedMs is the time of the last state change: the end of an ended job.
	ChangedMs int64
}

// DamagedJobBackup is one store with the backup and the restore service over
// it. Each store of one case has the same backup target.
type DamagedJobBackup struct {
	Namespaces namespace.Store
	Audit      audit.Store
	Jobs       job.Store
	Backups    *backup.Service
	Restores   *backup.RestoreService
	// Insert writes row to the jobs table of the live data.
	Insert func(ctx context.Context, row DamagedJobRow) error
}

// DamagedJobBackupFactory returns a fresh store of the kind production over the
// backup target.
type DamagedJobBackupFactory func(t *testing.T, target blob.Store) DamagedJobBackup

// Values of the damaged job cases.
const (
	damagedJobID      = "job-dmg1"
	damagedJobUnit    = "ws-1"
	damagedJobBody    = "not json, with a value that must not reach the backup"
	damagedJobCreated = 1_700_000_000_000
	damagedJobEnded   = 1_700_000_060_000
)

// RunDamagedJobBackup proves what a backup does with a job row that the server
// cannot read. A job that ended does not stop a restore: the backup keeps the
// line of the job and leaves out its body. A job that did not end stops it.
func RunDamagedJobBackup(t *testing.T, newStore DamagedJobBackupFactory) {
	t.Helper()

	t.Run("a backup with an ended damaged job restores and keeps the line of the job", func(t *testing.T) {
		t.Parallel()
		testEndedDamagedJob(t, newStore)
	})
	t.Run("a check-only restore names the jobs and writes no audit entry for them", func(t *testing.T) {
		t.Parallel()
		testDamagedJobCheckOnly(t, newStore)
	})
	t.Run("a backup with a damaged job that did not end is refused", func(t *testing.T) {
		t.Parallel()
		testRunningDamagedJob(t, newStore, damagedJobBody)
	})
	t.Run("a job that did not end and has the body of a left out job is refused", func(t *testing.T) {
		t.Parallel()
		testRunningDamagedJob(t, newStore, backup.LeftOutJobBody)
	})
	t.Run("a damaged time of an ended job does not stop a backup and a restore", func(t *testing.T) {
		t.Parallel()
		testDamagedJobTime(t, newStore)
	})
	t.Run("a manifest that hides or invents a job is refused", func(t *testing.T) {
		t.Parallel()
		testDamagedJobManifest(t, newStore)
	})
}

// leftOutJobHead is the part of an audit text that names the job of a case.
const leftOutJobHead = "job " + damagedJobID + " of unit " + damagedJobUnit + " in namespace acme, failed at "

// leftOutAudit returns the audit entries of b that name the job of a case and
// whose object has the prefix head.
func leftOutAudit(t *testing.T, b DamagedJobBackup, head string) []audit.Entry {
	t.Helper()

	listing, err := b.Audit.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit log: %v", err)
	}

	return slices.DeleteFunc(listing.Entries, func(e audit.Entry) bool {
		return !strings.HasPrefix(e.Object, head) || !strings.Contains(e.Object, leftOutJobHead)
	})
}

// checkLeftOut checks that left names the job of a case and nothing else.
func checkLeftOut(t *testing.T, where string, left *backup.LeftOutJobs) {
	t.Helper()

	if left == nil || left.Count != 1 || len(left.Jobs) != 1 {
		t.Fatalf("%s names %+v, want the job %s", where, left, damagedJobID)
	}

	got := left.Jobs[0]
	if got.ID != damagedJobID || got.Namespace != "acme" || got.UnitID != damagedJobUnit ||
		got.State != string(job.StateFailed) || !got.CreatedAt.Equal(time.UnixMilli(damagedJobCreated)) ||
		!got.EndedAt.Equal(time.UnixMilli(damagedJobEnded)) {
		t.Fatalf("%s names %+v, want the columns of the row", where, got)
	}
}

// checkBackupNamesJob checks that the manifest, the check and the audit log of
// b name the job that backup id left out.
func checkBackupNamesJob(t *testing.T, b DamagedJobBackup, id backup.ID) {
	t.Helper()

	manifest, err := b.Backups.ReadManifest(t.Context(), id)
	if err != nil {
		t.Fatalf("read the manifest: %v", err)
	}

	checkLeftOut(t, "the manifest", manifest.LeftOutJobs)

	left, err := b.Backups.Check(t.Context(), id)
	if err != nil {
		t.Fatalf("check the backup = %v, want nil", err)
	}

	checkLeftOut(t, "the check", &left)

	if n := len(leftOutAudit(t, b, "backup "+id.String()+" ")); n != 1 {
		t.Fatalf("the audit log holds %d entries for the job of backup %s, want 1", n, id)
	}
}

func testDamagedJobCheckOnly(t *testing.T, newStore DamagedJobBackupFactory) {
	t.Helper()

	target := openWorkerBlobs(t)
	b := newStore(t, target)

	if err := b.Insert(t.Context(), damagedJobRow(damagedJobNamespace(t, b))); err != nil {
		t.Fatalf("insert the damaged job: %v", err)
	}

	row := runDamagedJobRestore(t, b, backUpDamagedJob(t, b), true)
	if row.State != backup.RestoreSucceeded || row.DevReport == nil {
		t.Fatalf("restore = %s with %q and report %+v, want succeeded", row.State, row.Error, row.DevReport)
	}

	checkLeftOut(t, "the restore", row.DevReport.LeftOutJobs)

	if n := len(leftOutAudit(t, b, "restore ")); n != 0 {
		t.Fatalf("the check-only restore wrote %d audit entries for the job, want 0", n)
	}
}

// testDamagedJobTime proves that a time that JSON cannot hold does not stop a
// backup, and that the restore names the job without the time.
func testDamagedJobTime(t *testing.T, newStore DamagedJobBackupFactory) {
	t.Helper()

	target := openWorkerBlobs(t)
	b := newStore(t, target)
	row := damagedJobRow(damagedJobNamespace(t, b))
	row.CreatedMs, row.ChangedMs = -1<<62, 1<<60

	if err := b.Insert(t.Context(), row); err != nil {
		t.Fatalf("insert the damaged job: %v", err)
	}

	id := backUpDamagedJob(t, b)

	left, err := b.Backups.Check(t.Context(), id)
	if err != nil || left.Count != 1 || !left.Jobs[0].EndedAt.IsZero() || !left.Jobs[0].CreatedAt.IsZero() {
		t.Fatalf("check the backup = %+v with %v, want the job without its times", left, err)
	}

	restored := runDamagedJobRestore(t, b, id, false)
	if restored.State != backup.RestoreSucceeded {
		t.Fatalf("restore = %s with %q, want succeeded", restored.State, restored.Error)
	}
}

// testDamagedJobManifest changes the list of a manifest in the target. The
// check and the restore compare it with the rows and refuse the backup.
func testDamagedJobManifest(t *testing.T, newStore DamagedJobBackupFactory) {
	t.Helper()

	target := openWorkerBlobs(t)
	b := newStore(t, target)

	if err := b.Insert(t.Context(), damagedJobRow(damagedJobNamespace(t, b))); err != nil {
		t.Fatalf("insert the damaged job: %v", err)
	}

	id := backUpDamagedJob(t, b)
	key, manifest := damagedJobManifest(t, target)

	hidden := bytes.Replace(manifest, []byte(`"leftOutJobs"`), []byte(`"otherJobs"`), 1)
	renamed := bytes.ReplaceAll(manifest, []byte(damagedJobID), []byte("job-dmg9"))

	for name, changed := range map[string][]byte{"hides": hidden, "renames": renamed} {
		if bytes.Equal(changed, manifest) {
			t.Fatalf("the manifest that %s the job is the same", name)
		}

		replaceObject(t, target, key, changed)

		if _, err := b.Backups.Check(t.Context(), id); !errors.Is(err, backup.ErrCorrupt) {
			t.Fatalf("check of a manifest that %s the job = %v, want ErrCorrupt", name, err)
		}

		if row := runDamagedJobRestore(t, b, id, false); row.State != backup.RestoreFailed {
			t.Fatalf("restore of a manifest that %s the job = %s, want failed", name, row.State)
		}
	}

	checkHostileReason(t, b, id, func(change func(manifest []byte) []byte) {
		replaceObject(t, target, key, change(manifest))
	})

	// An answer shows the manifest without the check of the rows, so the read
	// of the manifest alone refuses a list that no backup writes.
	negative := bytes.Replace(manifest, []byte(`"leftOutJobs":{"count":1`), []byte(`"leftOutJobs":{"count":-7`), 1)
	if bytes.Equal(negative, manifest) {
		t.Fatal("the manifest with a negative count is the same")
	}

	replaceObject(t, target, key, negative)

	if _, err := b.Backups.ReadManifest(t.Context(), id); !errors.Is(err, backup.ErrCorrupt) {
		t.Fatalf("read a manifest with a negative count = %v, want ErrCorrupt", err)
	}
}

// checkHostileReason changes the reason of the job in the manifest to a text
// that names another job. The backup restores, and neither the check nor the
// audit entry names the other job.
func checkHostileReason(
	t *testing.T, b DamagedJobBackup, id backup.ID, replace func(change func(manifest []byte) []byte),
) {
	t.Helper()

	replace(func(manifest []byte) []byte {
		return bytes.Replace(manifest, []byte(backup.ReasonBodyJSON), []byte("x); job job-real of unit ws-9 (y"), 1)
	})

	left, err := b.Backups.Check(t.Context(), id)
	if err != nil || left.Count != 1 || left.Jobs[0].Reason != backup.ReasonNotKnown {
		t.Fatalf("check with a hostile reason = %+v with %v, want the reason %q", left, err, backup.ReasonNotKnown)
	}

	if row := runDamagedJobRestore(t, b, id, false); row.State != backup.RestoreSucceeded {
		t.Fatalf("restore with a hostile reason = %s with %q, want succeeded", row.State, row.Error)
	}

	entries := leftOutAudit(t, b, "restore ")
	if len(entries) != 1 || strings.Contains(entries[0].Object, "job-real") {
		t.Fatalf("audit entries of the restore = %+v, want one that names no other job", entries)
	}
}

// replaceObject writes data to key in target in place of the old object.
func replaceObject(t *testing.T, target blob.Store, key blob.Key, data []byte) {
	t.Helper()

	if err := target.Delete(t.Context(), key); err != nil {
		t.Fatalf("delete %s: %v", key, err)
	}

	if err := target.Put(t.Context(), key, bytes.NewReader(data)); err != nil {
		t.Fatalf("write %s: %v", key, err)
	}
}

// damagedJobManifest returns the key and the bytes of the one manifest in
// target.
func damagedJobManifest(t *testing.T, target blob.Store) (blob.Key, []byte) {
	t.Helper()

	var (
		key  blob.Key
		data []byte
	)

	err := blob.Walk(t.Context(), target, "backups/", func(obj blob.Object) error {
		if !strings.HasSuffix(obj.Key.String(), "/manifest.json") {
			return nil
		}

		key = obj.Key

		r, err := target.Get(t.Context(), key)
		if err != nil {
			return err
		}

		data, err = io.ReadAll(r)

		return errors.Join(err, r.Close())
	})
	if err != nil || len(data) == 0 {
		t.Fatalf("read the manifest = %d bytes with %v", len(data), err)
	}

	return key, data
}

// testRunningDamagedJob proves that a job that did not end stops the restore,
// with body as its stored body.
func testRunningDamagedJob(t *testing.T, newStore DamagedJobBackupFactory, body string) {
	t.Helper()

	target := openWorkerBlobs(t)
	b := newStore(t, target)
	ended := damagedJobRow(damagedJobNamespace(t, b))

	running := ended
	running.ID, running.Unit, running.State, running.Seq = "job-dmg2", "ws-2", job.StateRunning, 2
	running.Body = body

	for _, row := range []DamagedJobRow{ended, running} {
		if err := b.Insert(t.Context(), row); err != nil {
			t.Fatalf("insert the job %s: %v", row.ID, err)
		}
	}

	id := backUpDamagedJob(t, b)
	want := "damaged job job-dmg2 of unit ws-2: "

	if _, err := b.Backups.Check(t.Context(), id); !errors.Is(err, backup.ErrCorrupt) ||
		!strings.Contains(err.Error(), want) {
		t.Fatalf("check the backup = %v, want ErrCorrupt with %q", err, want)
	}

	if row := runDamagedJobRestore(t, b, id, false); row.State != backup.RestoreFailed ||
		!strings.HasPrefix(row.Error, want) {
		t.Fatalf("restore = %s with %q, want failed with %q", row.State, row.Error, want)
	}
}

// damagedJobRow returns the row of a failed job.
func damagedJobRow(ns namespace.ID) DamagedJobRow {
	return DamagedJobRow{
		ID: damagedJobID, Namespace: ns, Unit: damagedJobUnit, State: job.StateFailed, Body: damagedJobBody, Seq: 1,
		CreatedMs: damagedJobCreated, ChangedMs: damagedJobEnded,
	}
}

// damagedJobNamespace makes the namespace acme in b.
func damagedJobNamespace(t *testing.T, b DamagedJobBackup) namespace.ID {
	t.Helper()

	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: time.UnixMilli(damagedJobCreated).UTC(), Name: "acme",
		PrimaryInstallation: "test", FailoverVersion: 1,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := b.Namespaces.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	return ns.ID
}

// backUpDamagedJob backs b up and returns the ID of the backup.
func backUpDamagedJob(t *testing.T, b DamagedJobBackup) backup.ID {
	t.Helper()

	id := backup.ID(ident.NewID("bkp-"))
	if _, err := b.Backups.Run(t.Context(), id); err != nil {
		t.Fatalf("run backup %s: %v", id, err)
	}

	return id
}

// runDamagedJobRestore restores backup id into b and returns the ended row.
func runDamagedJobRestore(t *testing.T, b DamagedJobBackup, id backup.ID, checkOnly bool) backup.RestoreRecord {
	t.Helper()

	restoreID := backup.MintRestoreID()

	err := b.Restores.Start(t.Context(), restoreID, backup.RestoreRequest{
		BackupID: id, PreBackupID: "", CheckOnly: checkOnly, Force: false, RequestedBy: "tester",
		KeepAccessTables: false,
	})
	if err != nil {
		t.Fatalf("start restore: %v", err)
	}

	var last backup.RestoreRecord

	// Each caller checks the state, so a restore that never ends fails there.
	for range 2*len(backup.RestoreSteps()) + 10 {
		row, getErr := b.Restores.Get(t.Context(), restoreID)
		if getErr != nil {
			t.Fatalf("get restore %s: %v", restoreID, getErr)
		}

		last = row
		if row.State == backup.RestoreSucceeded || row.State == backup.RestoreFailed {
			break
		}

		if runErr := b.Restores.RunOnce(t.Context()); runErr != nil && !errors.Is(runErr, durable.ErrNoWork) {
			t.Fatalf("run restore %s: %v", restoreID, runErr)
		}
	}

	return last
}

func testEndedDamagedJob(t *testing.T, newStore DamagedJobBackupFactory) {
	t.Helper()

	target := openWorkerBlobs(t)
	src := newStore(t, target)

	if err := src.Insert(t.Context(), damagedJobRow(damagedJobNamespace(t, src))); err != nil {
		t.Fatalf("insert the damaged job: %v", err)
	}

	id := backUpDamagedJob(t, src)

	checkBackupNamesJob(t, src, id)
	checkNoDamagedBody(t, target)

	dst := newStore(t, target)

	row := runDamagedJobRestore(t, dst, id, false)
	if row.State != backup.RestoreSucceeded || row.DevReport == nil {
		t.Fatalf("restore = %s with %q and report %+v, want succeeded", row.State, row.Error, row.DevReport)
	}

	checkLeftOut(t, "the restore", row.DevReport.LeftOutJobs)

	if !slices.ContainsFunc(row.Warnings(), func(w backup.RestoreWarning) bool {
		return w.Code == backup.WarnJobsLeftOut
	}) {
		t.Fatalf("warnings = %+v, want %s", row.Warnings(), backup.WarnJobsLeftOut)
	}

	if entries := leftOutAudit(t, dst, "restore "+row.ID.String()+" "); len(entries) != 1 ||
		entries[0].Subject != "tester" {
		t.Fatalf("audit entries of the restore for the job = %+v, want one of tester", entries)
	}

	checkRestoredDamagedJob(t, dst)

	// The restored server can back up and restore again, and still names the job.
	checkBackupNamesJob(t, dst, backUpDamagedJob(t, dst))
}

// checkRestoredDamagedJob checks that the job list of b keeps the line of the
// job, and that the job stays damaged.
func checkRestoredDamagedJob(t *testing.T, b DamagedJobBackup) {
	t.Helper()

	page, err := b.Jobs.List(t.Context(), job.Filter{
		Namespace: "acme", UnitID: "", States: nil, Limit: 10, After: "",
		StateChangedBefore: time.Time{}, StateChangedAfter: time.Time{},
	})
	if err != nil {
		t.Fatalf("list the jobs after the restore: %v", err)
	}

	if len(page.Damaged) != 1 || page.Damaged[0].ID != damagedJobID || page.Damaged[0].UnitID != damagedJobUnit ||
		page.Damaged[0].State != job.StateFailed {
		t.Fatalf("damaged jobs after the restore = %+v, want the line of %s", page.Damaged, damagedJobID)
	}

	// The restored job stays damaged, so no action can use it.
	if _, err := b.Jobs.Get(t.Context(), damagedJobID); !errors.Is(err, job.ErrDamaged) {
		t.Fatalf("get the job after the restore = %v, want ErrDamaged", err)
	}
}

// checkNoDamagedBody checks that no table file in target holds the body of the
// damaged job.
func checkNoDamagedBody(t *testing.T, target blob.Store) {
	t.Helper()

	files := 0

	err := blob.Walk(t.Context(), target, "backups/", func(obj blob.Object) error {
		if !strings.HasSuffix(obj.Key.String(), "/sql/jobs.jsonl.gz") {
			return nil
		}

		files++

		if text := readGzipObject(t, target, obj.Key); strings.Contains(text, damagedJobBody) ||
			!strings.Contains(text, damagedJobID) {
			t.Fatalf("the jobs file = %q, want the job without its body", text)
		}

		return nil
	})
	if err != nil {
		t.Fatalf("list the backup target: %v", err)
	}

	if files != 1 {
		t.Fatalf("the target holds %d jobs files, want 1", files)
	}
}

// readGzipObject returns the unpacked text of the object key.
func readGzipObject(t *testing.T, target blob.Store, key blob.Key) string {
	t.Helper()

	r, err := target.Get(t.Context(), key)
	if err != nil {
		t.Fatalf("get %s: %v", key, err)
	}

	defer func() {
		if closeErr := r.Close(); closeErr != nil {
			t.Errorf("close %s: %v", key, closeErr)
		}
	}()

	gz, err := gzip.NewReader(r)
	if err != nil {
		t.Fatalf("open %s: %v", key, err)
	}

	data, err := io.ReadAll(gz)
	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}

	return string(data)
}
