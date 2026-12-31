package storetest

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/blob"
)

// restorePinCases are the cases of a restore that fails after its swap: a
// backup target that changes or does not answer, and a live blob that differs.
// The row of each says that the database is restored.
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
		{
			name: "a changed blob next to a good one after the swap is the only one that is not written",
			test: testGoodAndChangedBlobAfterSwap,
		},
		{
			name: "a manifest of an unknown kind after the swap says that the database is restored",
			test: testUnknownKindAfterSwap,
		},
		{
			name: "a target that does not answer after the swap says that the database is restored",
			test: testTargetGoneAfterSwap,
		},
		{
			name: "a live blob that differs after the swap is named and stays",
			test: testLiveBlobDiffersAfterSwap,
		},
	}
}

// targetChange says what changes in the backup target next to the blob.
type targetChange struct {
	// manifest says that the manifest names the bytes of the changed blob.
	manifest bool
}

// restoreAfterChange runs a restore of the backup of the rig, stops it after
// its swap, runs change, and drives the restore to its end. It proves that the
// restore failed, that its text holds each part of want and the state of the
// data, and that the audit log has one entry of the failure.
func (r *workerRig) restoreAfterChange(t *testing.T, change func(), want ...string) backup.RestoreRecord {
	t.Helper()

	gate := newStepGate(t, r, backup.RestoreStepAfterApply, gatePauseLive)
	a := r.service(
		t,
		workerService{owner: "instance-a", ops: gate, live: nil, maint: nil, blobs: nil, lockWait: 0, afterApply: nil},
	)

	id := r.start(t, a, false, false)
	done := runAsync(t, a, gate)
	r.waitReached(t, gate, done)

	change()
	gate.open()
	<-done

	row := r.driveToEnd(t, a, id)
	if row.State != backup.RestoreFailed {
		t.Fatalf("restore = %q, want failed", row.State)
	}

	for _, part := range append(want, ": "+backup.AfterSwapText+": ") {
		if !strings.Contains(row.Error, part) {
			t.Errorf("restore error = %q, want it to hold %q", row.Error, part)
		}
	}

	failed := "restore " + id.String() + " of backup " + r.backupID.String() + " failed after the swap"
	if n := r.restoreEntries(t, failed); n != 1 {
		t.Errorf("audit entries of the failure after the swap = %d, want 1", n)
	}

	return row
}

// mustRestoreAgain restores the backup of the rig with a new service, and
// proves that the live key holds want.
func (r *workerRig) mustRestoreAgain(t *testing.T, want []byte) {
	t.Helper()

	row := r.restoreAgain(t)
	if row.State != backup.RestoreSucceeded {
		t.Fatalf("second restore = %q %q, want succeeded", row.State, row.Error)
	}

	if !bytes.Equal(r.liveBlobBytes(t), want) {
		t.Fatal("the live key does not hold the bytes of the backup after the second restore")
	}
}

// restoreAgain restores the backup of the rig with a new service to its end.
func (r *workerRig) restoreAgain(t *testing.T) backup.RestoreRecord {
	t.Helper()

	b := r.service(
		t,
		workerService{owner: "instance-b", ops: nil, live: nil, maint: nil, blobs: nil, lockWait: 0, afterApply: nil},
	)

	return r.driveToEnd(t, b, r.start(t, b, false, false))
}

// deleteLive deletes key from the live store.
func (r *workerRig) deleteLive(t *testing.T, key blob.Key) {
	t.Helper()

	if err := r.live.Store.Delete(t.Context(), key); err != nil {
		t.Fatalf("delete the live blob %s: %v", key, err)
	}
}

// restorePre is the command of the row text that restores the backup from
// before the restore.
func restorePre(row backup.RestoreRecord) string {
	return backup.AfterSwapCommand + row.PreBackupID.String() + " "
}

// testChangeAfterSwap deletes a live blob that the restored data names after
// the swap, and puts other bytes at its key in the backup. When the manifest
// changes too, it names the size and the MD5 of the other bytes. The restore
// must fail and write nothing. A restore of the backup from before it names the
// changed object, and succeeds when the object is back.
func testChangeAfterSwap(t *testing.T, newStore RestoreFactory, change targetChange) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	source := mustBlobKey(t, "blobs/"+r.seed.liveBlob.String())
	manifestKey := r.manifestKey(t)
	good, goodManifest := r.backupBlobBytes(t), readBlob(t, r.target, manifestKey.String())
	other := []byte("bytes that no check before the swap read")

	differs := "object " + strconv.Quote(source.String()) + " of the backup has other bytes than the manifest names"
	event := "stopped at blob " + strconv.Quote(r.seed.liveBlob.String())
	want := differs

	if change.manifest {
		want = "the manifest of backup " + r.backupID.String() + " changed during the restore"
		event = "refused backup " + r.backupID.String() + ": its manifest changed during the restore"
	}

	row := r.restoreAfterChange(t, func() {
		r.deleteLive(t, r.seed.liveBlob)
		putBlob(t, r.target, source, other)

		if change.manifest {
			putBlob(t, r.target, manifestKey, manifestNaming(t, goodManifest, r.seed.liveBlob, other))
		}
	}, want)

	r.mustNoLiveBlob(t)

	if !strings.Contains(row.Error, restorePre(row)) {
		t.Errorf("restore error = %q, want the command %q", row.Error, restorePre(row))
	}

	if n := r.restoreEntries(t, "restore "+row.ID.String()+" "+event); n != 1 {
		t.Errorf("audit entries %q = %d, want 1", event, n)
	}

	// The backups share the blobs of the target, so the backup from before the
	// restore needs the object with its own bytes too.
	r.backupID = row.PreBackupID

	if again := r.restoreAgain(t); again.State != backup.RestoreFailed || !strings.HasPrefix(again.Error, differs) ||
		strings.Contains(again.Error, backup.AfterSwapText) {
		t.Errorf("restore with the changed object = %q %q, want failed with the key and no word on a restored database",
			again.State, again.Error)
	}

	putBlob(t, r.target, source, good)
	r.mustRestoreAgain(t, good)
}

// testGoodAndChangedBlobAfterSwap loses two live blobs after the swap. The
// backup has the good bytes of one and other bytes for the other one. The
// restore can write the good one, and must not write the changed one.
func testGoodAndChangedBlobAfterSwap(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	second := r.addSecondBlob(t)
	source := mustBlobKey(t, "blobs/"+r.seed.liveBlob.String())
	good, goodSecond := r.backupBlobBytes(t), readBlob(t, r.target, "blobs/"+second.String())

	r.restoreAfterChange(t, func() {
		r.deleteLive(t, r.seed.liveBlob)
		r.deleteLive(t, second)
		putBlob(t, r.target, source, []byte("bytes that no check before the swap read"))
	}, strconv.Quote(source.String()))

	r.mustNoLiveBlob(t)

	reader, err := r.live.Get(t.Context(), second)
	if err == nil {
		if closeErr := reader.Close(); closeErr != nil {
			t.Errorf("close the second live blob: %v", closeErr)
		}

		if got := readBlob(t, r.live.Store, second.String()); !bytes.Equal(got, goodSecond) {
			t.Errorf("second live blob = %q, want the bytes of the backup or no blob", got)
		}
	} else if !errors.Is(err, blob.ErrNotFound) {
		t.Fatalf("read the second live blob: %v", err)
	}

	// Two of two missing live blobs stop a restore, so the operator first copies
	// one of them from the backup.
	putBlob(t, r.target, source, good)
	putBlob(t, r.live.Store, second, goodSecond)
	r.mustRestoreAgain(t, good)
}

// addSecondBlob makes a second item key in the live store of the rig, takes the
// backup of the rig again, and returns the key of the blob.
func (r *workerRig) addSecondBlob(t *testing.T) blob.Key {
	t.Helper()

	source := &ItemKeyBackupRig{Store: r.st, Backups: nil, Restores: nil, Live: r.live.Store}

	ns, err := r.st.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("get namespace acme: %v", err)
	}

	sealer, blobs := itemKeySealerOf(t, source, r.key)
	made := newItemKeyIn(t, source, sealer, ns, mustItemRef(t, r.seed.liveRef.Scope, "pln-second"))
	r.backupID = backup.ID(ident.NewID("bkp-"))

	if _, err := r.backups.Run(t.Context(), r.backupID); err != nil {
		t.Fatalf("run backup %s: %v", r.backupID, err)
	}

	return itemKeyBlobKey(t, blobs, ns.ID, made)
}

// testUnknownKindAfterSwap changes the kind in the manifest after the swap to
// one that the reader refuses.
func testUnknownKindAfterSwap(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	manifestKey := r.manifestKey(t)

	row := r.restoreAfterChange(t, func() {
		var manifest backup.Manifest
		if err := json.Unmarshal(readBlob(t, r.target, manifestKey.String()), &manifest); err != nil {
			t.Fatalf("decode the manifest: %v", err)
		}

		manifest.InstallationKind = "unknown"

		raw, err := json.Marshal(manifest)
		if err != nil {
			t.Fatalf("encode the manifest: %v", err)
		}

		putBlob(t, r.target, manifestKey, raw)
	}, "the manifest of backup "+r.backupID.String()+" changed during the restore")

	if !strings.Contains(row.Error, restorePre(row)) {
		t.Errorf("restore error = %q, want the command %q", row.Error, restorePre(row))
	}
}

// goneTarget is a backup target that stops to answer when gone is true.
type goneTarget struct {
	blob.Store

	gone atomic.Bool
}

// errTargetGone is the error of a target that does not answer.
var errTargetGone = errors.New("the backup target does not answer")

// Get implements blob.Store.
func (g *goneTarget) Get(ctx context.Context, key blob.Key) (io.ReadCloser, error) {
	if g.gone.Load() {
		return nil, errTargetGone
	}

	reader, err := g.Store.Get(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("get: %w", err)
	}

	return reader, nil
}

// testTargetGoneAfterSwap stops the backup target after the swap for all tries
// of the step. The backup can be good, so the text does not say corrupt, and
// its command restores the same backup again.
func testTargetGoneAfterSwap(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	good := r.backupBlobBytes(t)
	target := &goneTarget{Store: r.target, gone: atomic.Bool{}}
	r.target = target

	row := r.restoreAfterChange(t, func() {
		r.deleteLive(t, r.seed.liveBlob)
		target.gone.Store(true)
	}, backup.AfterSwapCommand+r.backupID.String()+" again")

	if strings.Contains(row.Error, "corrupt") || strings.Contains(row.Error, errTargetGone.Error()) {
		t.Errorf("restore error = %q, want no word on a corrupt backup and no driver text", row.Error)
	}

	target.gone.Store(false)
	r.mustRestoreAgain(t, good)
}

// testLiveBlobDiffersAfterSwap puts other bytes at a live key after the swap.
// The backup is good, so the text names the live key and not the backup, and
// the restore leaves the bytes.
func testLiveBlobDiffersAfterSwap(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	good, other := r.backupBlobBytes(t), []byte("bytes that another program wrote")

	row := r.restoreAfterChange(t, func() { putBlob(t, r.live.Store, r.seed.liveBlob, other) },
		"live blob "+strconv.Quote(r.seed.liveBlob.String())+" has other bytes than backup "+r.backupID.String(),
		"put the bytes of the backup at the key of this live blob, then "+
			backup.AfterSwapCommand+r.backupID.String()+" again")

	if strings.Contains(row.Error, "corrupt") {
		t.Errorf("restore error = %q, want no word on a corrupt backup", row.Error)
	}

	if !bytes.Equal(r.liveBlobBytes(t), other) {
		t.Error("the restore changed the live blob that differs")
	}

	putBlob(t, r.live.Store, r.seed.liveBlob, good)
	r.mustRestoreAgain(t, good)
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
