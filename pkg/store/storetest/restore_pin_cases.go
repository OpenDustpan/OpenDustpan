package storetest

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/blob"
)

// restorePinCases are the cases of a backup target that changes after the
// swap of a restore.
func restorePinCases() []restoreCase {
	return []restoreCase{
		{
			name: "a manifest and a blob that change after the swap write no live blob",
			test: func(t *testing.T, newStore RestoreFactory) {
				t.Helper()
				testChangeAfterSwap(t, newStore, targetChange{manifest: true})
			},
		},
		{
			name: "a blob that changes after the swap writes no live blob",
			test: func(t *testing.T, newStore RestoreFactory) {
				t.Helper()
				testChangeAfterSwap(t, newStore, targetChange{manifest: false})
			},
		},
	}
}

// targetChange says what changes in the backup target next to the blob.
type targetChange struct {
	// manifest says that the manifest names the bytes of the changed blob.
	manifest bool
}

// testChangeAfterSwap stops a restore after its swap, deletes a live blob that
// the restored data names, and puts other bytes at its key in the backup. When
// the manifest changes too, it names the size and the MD5 of the other bytes. The
// restore must fail and write nothing. A second restore must succeed and write
// the blob.
func testChangeAfterSwap(t *testing.T, newStore RestoreFactory, change targetChange) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	gate := newStepGate(t, r, backup.RestoreStepAfterApply, gatePauseLive)
	a := r.service(
		t,
		workerService{owner: "instance-a", ops: gate, live: nil, maint: nil, blobs: nil, lockWait: 0, afterApply: nil},
	)

	id := r.start(t, a, false, false)
	done := runAsync(t, a, gate)
	r.waitReached(t, gate, done)

	if err := r.live.Store.Delete(t.Context(), r.seed.liveBlob); err != nil {
		t.Fatalf("delete the live blob: %v", err)
	}

	source := mustBlobKey(t, "blobs/"+r.seed.liveBlob.String())
	manifestKey := r.manifestKey(t)
	good, goodManifest := r.backupBlobBytes(t), readBlob(t, r.target, manifestKey.String())
	other := []byte("bytes that no check before the swap read")

	putBlob(t, r.target, source, other)

	if change.manifest {
		putBlob(t, r.target, manifestKey, manifestNaming(t, goodManifest, r.seed.liveBlob, other))
	}

	gate.open()
	<-done

	row := r.driveToEnd(t, a, id)

	r.mustNoLiveBlob(t)

	state := backup.ErrCorrupt.Error() + ": " + backup.AfterSwapText
	if row.State != backup.RestoreFailed || !strings.HasPrefix(row.Error, state) ||
		!strings.Contains(row.Error, "opendustpan restore --backup "+row.PreBackupID.String()+" ") {
		t.Fatalf("restore = %q %q, want failed, with the state of the data and the backup from before it",
			row.State, row.Error)
	}

	failed := "restore " + id.String() + " of backup " + r.backupID.String() + " failed after the swap"
	if n := r.restoreEntries(t, failed); n != 1 {
		t.Fatalf("audit entries of the failure after the swap = %d, want 1", n)
	}

	// The backups share the blobs of the target, so each of them needs the blob
	// with its own bytes. The command of the error text restores the backup from
	// before the restore, while the manifest of the first backup stays changed.
	putBlob(t, r.target, source, good)

	if change.manifest {
		r.backupID = row.PreBackupID
	}

	b := r.service(
		t,
		workerService{owner: "instance-b", ops: nil, live: nil, maint: nil, blobs: nil, lockWait: 0, afterApply: nil},
	)

	again := r.driveToEnd(t, b, r.start(t, b, false, false))
	if again.State != backup.RestoreSucceeded {
		t.Fatalf("second restore = %q %q, want succeeded", again.State, again.Error)
	}

	if !bytes.Equal(r.liveBlobBytes(t), good) {
		t.Fatal("the second restore did not write the bytes of the backup")
	}
}

// mustNoLiveBlob reports an error when the live store holds the item key blob.
func (r *workerRig) mustNoLiveBlob(t *testing.T) {
	t.Helper()

	reader, err := r.live.Get(t.Context(), r.seed.liveBlob)
	if errors.Is(err, blob.ErrNotFound) {
		return
	}

	if err != nil {
		t.Fatalf("read the live blob: %v", err)
	}

	if closeErr := reader.Close(); closeErr != nil {
		t.Errorf("close the live blob: %v", closeErr)
	}

	t.Errorf("the live key holds %q, want no blob from the changed backup", r.liveBlobBytes(t))
}

// manifestKey returns the key of the manifest that the live pointer of the
// backup of the rig names.
func (r *workerRig) manifestKey(t *testing.T) blob.Key {
	t.Helper()

	dir := "backups/" + r.backupID.String() + "/"

	var pointer struct {
		Attempt string `json:"attempt"`
	}

	if err := json.Unmarshal(readBlob(t, r.target, dir+"live.json"), &pointer); err != nil {
		t.Fatalf("decode the live pointer: %v", err)
	}

	return mustBlobKey(t, dir+pointer.Attempt+"/manifest.json")
}

// manifestNaming returns raw with the size and the MD5 of data for key.
func manifestNaming(t *testing.T, raw []byte, key blob.Key, data []byte) []byte {
	t.Helper()

	var manifest backup.Manifest

	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("decode the manifest: %v", err)
	}

	sum := blob.NewMD5()
	_, _ = sum.Write(data)

	named := 0

	for i := range manifest.Blobs {
		if manifest.Blobs[i].Key == key.String() {
			manifest.Blobs[i].Size, manifest.Blobs[i].MD5 = int64(len(data)), hex.EncodeToString(sum.Sum(nil))
			named++
		}
	}

	if named != 1 {
		t.Fatalf("the manifest names the blob %d times, want 1", named)
	}

	out, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("encode the manifest: %v", err)
	}

	return out
}
