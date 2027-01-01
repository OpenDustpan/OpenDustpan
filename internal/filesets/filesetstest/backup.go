package filesetstest

import (
	"context"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/filesets"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// BackupBackend is what a SQL store gives the cases of the backup and of the
// purge.
type BackupBackend interface {
	Backend
	storetest.JobInventoryStore
	storetest.PortableRestoreStore
	// ApplyStagingKeepingAccess applies a staged backup and keeps the live
	// principals and grants.
	ApplyStagingKeepingAccess(ctx context.Context) (backup.KeepAccessResult, error)
	// PurgeWorkspace removes a deleted workspace for good.
	PurgeWorkspace(ctx context.Context, id workspace.ID, fence namespace.Fence, dueBy time.Time, e audit.Entry) error
}

// BackupFixture is one empty SQL store.
type BackupFixture struct {
	Backend BackupBackend
	Store   filesets.Store
}

// RunBackup runs the cases of the backup and of the purge.
func RunBackup(t *testing.T, newFixture func(t *testing.T) BackupFixture) {
	t.Helper()

	for _, kind := range storetest.RestoreKinds() {
		t.Run("redaction after the backup/"+kind.Name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			w := newWorld(t, Fixture{Backend: f.Backend, Store: f.Store})
			restoreRedaction(t, w, f.Backend, kind)
		})
	}

	for name, test := range map[string]func(*testing.T, *world, BackupBackend){
		"restore": func(t *testing.T, w *world, b BackupBackend) {
			t.Helper()
			backupRestore(t, w, b, b.ApplyStaging)
		},
		"restore that keeps the access": func(t *testing.T, w *world, b BackupBackend) {
			t.Helper()
			backupRestore(t, w, b, func(ctx context.Context) error {
				_, err := b.ApplyStagingKeepingAccess(ctx)

				return err
			})
		},
		"purge": backupPurge,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			test(t, newWorld(t, Fixture{Backend: f.Backend, Store: f.Store}), f.Backend)
		})
	}
}

// backupRestore proves that a backup names the tar file of each file set that
// opens, and no other, and that a file set opens after the restore.
func backupRestore(t *testing.T, w *world, b BackupBackend, apply func(context.Context) error) {
	t.Helper()

	kept := w.mustPut(t, w.unit(unitOne), convert(t, planSecret))
	redacted := w.mustPut(t, w.unit(unitTwo), convert(t, planSecret))
	w.mustReserve(t)

	_, err := w.vault.Redact(t.Context(), w.redaction(t, redacted), nil, redactEntry(redacted), w.acme.Fence())
	if err != nil {
		t.Fatalf("redact: %v", err)
	}

	files, sum, descs := storetest.PortableFiles(t, b)
	want := backup.BlobRef{
		MD5: kept.Stored.Digest.MD5, Key: w.key(t, kept).String(), Size: kept.Stored.Digest.Size, Sealed: false,
	}
	wantTarRefs(t, "backup", sum, want)

	staged, err := b.StagePortable(
		t.Context(),
		storetest.PortableOpener(files),
		backup.WantOf(sum),
		descs,
		storetest.StageAs(t, b),
	)
	if err != nil {
		t.Fatalf("stage: %v", err)
	}

	wantTarRefs(t, "staged backup", staged, want)

	// A file set of after the backup goes with the restore.
	late := w.mustPut(t, w.unit(unitOne), convert(t, "late = 1"))

	if err = apply(t.Context()); err != nil {
		t.Fatalf("apply: %v", err)
	}

	if raw, readErr := w.read(t.Context(), kept.Ref); readErr != nil || len(raw) == 0 {
		t.Errorf("file set after the restore: %d bytes, %v", len(raw), readErr)
	}

	if got, getErr := w.Get(t.Context(), redacted.Ref); getErr != nil || got.RedactedAt.IsZero() {
		t.Errorf("redacted file set after the restore = %+v, %v, want it redacted", got, getErr)
	}

	_, err = w.Get(t.Context(), late.Ref)
	wantErr(t, "file set of after the backup", err, filesets.ErrNotFound)

	fence := w.acme.Fence()
	fence.FailoverVersion++

	// The reserve is in the backup, so its put can end after the restore.
	if _, err := w.Commit(t.Context(), w.ref(unitOne, hashA), storedAs("tar-a"), fence); err != nil {
		t.Errorf("commit of a restored reserve: %v", err)
	}
}

func wantTarRefs(t *testing.T, what string, sum backup.Summary, want backup.BlobRef) {
	t.Helper()

	var got []backup.BlobRef

	for _, ref := range sum.Blobs {
		if isTar(ref.Key) {
			got = append(got, ref)
		}
	}

	if len(got) != 1 || got[0] != want {
		t.Errorf("tar files of the %s = %+v, want %+v", what, got, want)
	}

	for _, key := range sum.Unverified {
		if isTar(key) {
			t.Errorf("the %s does not copy %s", what, key)
		}
	}
}

func backupPurge(t *testing.T, w *world, b BackupBackend) {
	t.Helper()

	w.mustReserve(t)

	gone := w.mustPut(t, w.unit(unitOne), convert(t, planSecret))
	kept := w.mustPut(t, w.unit(unitTwo), convert(t, planSecret))
	ref := workspace.Ref{Namespace: w.acme.Name, Name: unitOne}
	deletion := inventory.Deletion{Entry: redactEntry(gone), PurgeAfter: now().Add(time.Hour)}
	deletion.Entry.At = now()

	checked, stateErr := workspace.NewCheckedState(unitOne, "", workspace.ResourcesNone)
	if stateErr != nil {
		t.Fatalf("checked state: %v", stateErr)
	}

	guard := workspace.DeleteGuard{State: checked, Mode: workspace.DeleteSafe}
	if err := b.DeleteWorkspace(t.Context(), ref, guard, w.acme.Fence(), deletion); err != nil {
		t.Fatalf("delete workspace: %v", err)
	}

	// A deleted workspace keeps its file sets until the purge, and takes no more.
	if _, err := w.Get(t.Context(), gone.Ref); err != nil {
		t.Errorf("file set of a deleted workspace: %v", err)
	}

	// The reserve of before the delete does not open it again.
	for what, r := range map[string]filesets.Ref{
		"new file set": w.ref(unitOne, hashB), "reserved file set": w.ref(unitOne, hashA),
	} {
		again := w.reserve(t)
		again.Ref = r
		again.Key = preparedKey(t, r)

		_, err := w.Reserve(t.Context(), again, w.acme.Fence())
		wantErr(t, "reserve in a deleted workspace, "+what, err, filesets.ErrUnitNotFound)
	}

	_, err := w.Commit(t.Context(), w.ref(unitOne, hashA), storedAs("tar-a"), w.acme.Fence())
	wantErr(t, "commit in a deleted workspace", err, filesets.ErrUnitNotFound)

	if err = b.PurgeWorkspace(t.Context(), unitOne, w.acme.Fence(), time.Time{}, deletion.Entry); err != nil {
		t.Fatalf("purge workspace: %v", err)
	}

	_, err = w.Get(t.Context(), gone.Ref)
	wantErr(t, "file set after the purge", err, filesets.ErrNotFound)

	if _, err = w.Get(t.Context(), kept.Ref); err != nil {
		t.Errorf("file set of the other workspace: %v", err)
	}
}

func restoreRedaction(t *testing.T, w *world, b BackupBackend, kind storetest.RestoreKind) {
	t.Helper()

	rec := w.mustPut(t, w.unit(unitOne), convert(t, planSecret))
	restore := storetest.SaveForRestore(t, b)
	r, err := w.vault.Redact(t.Context(), w.redaction(t, rec), nil, redactEntry(rec), w.acme.Fence())
	if err != nil {
		t.Fatalf("redact: %v", err)
	}

	restore(t, kind)

	got, err := w.Get(t.Context(), rec.Ref)
	if err != nil || !got.RedactedAt.Equal(r.At) {
		t.Errorf("file set after the restore = %v, %v, want the redaction time %v", got.RedactedAt, err, r.At)
	}

	ref, err := rec.Ref.Item().KeyRef()
	if err != nil {
		t.Fatalf("key reference: %v", err)
	}

	_, err = b.GetItemKey(t.Context(), ref)
	wantErr(t, "item key after the restore", err, secret.ErrShredded)

	_, err = w.read(t.Context(), rec.Ref)
	wantErr(t, "read after the restore", err, history.ErrRedacted)
}
