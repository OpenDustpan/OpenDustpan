package storetest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// clientEncryptedState is a state that the client encrypted, as OpenTofu writes
// it with state encryption.
const clientEncryptedState = `{"serial":3,"lineage":"l1","encrypted_data":"aa"}`

// failedBackup runs a backup that must fail, and returns its row.
func (r *blobDeleteRig) failedBackup(t *testing.T) backup.Record {
	t.Helper()

	id := backup.ID(ident.NewID("bkp-"))
	if err := r.backups.Start(t.Context(), id); err != nil {
		t.Fatalf("start backup: %v", err)
	}

	if _, err := r.backups.Await(t.Context(), id); err == nil {
		t.Fatalf("backup %s succeeded, want a failure", id)
	}

	row, err := r.store.GetBackup(t.Context(), id)
	if err != nil {
		t.Fatalf("get backup %s: %v", id, err)
	}

	if row.State != backup.StateFailed {
		t.Fatalf("backup %s = %s, want failed", id, row.State)
	}

	return row
}

// requireCause fails unless the backup of row has one audit entry with cause and
// its text holds each of want.
func (r *blobDeleteRig) requireCause(
	t *testing.T, row backup.Record, cause backup.FailureCause, want ...string,
) {
	t.Helper()

	for _, text := range want {
		if !strings.Contains(row.Error, text) {
			t.Errorf("text of the backup = %q, want %q in it", row.Error, text)
		}
	}

	listing, err := r.store.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit log: %v", err)
	}

	found := 0

	for i := range listing.Entries {
		e := listing.Entries[i]
		if e.Object == "backup "+row.ID.String() && e.Reason == "cause "+string(cause) {
			found++
		}
	}

	if found != 1 {
		t.Errorf("audit entries of the backup with the cause %s = %d, want 1", cause, found)
	}
}

// testBackupPurgeBeforeOpen purges a workspace after the snapshot of the backup
// and before the backup reads the rows of the states. The backup fails and says
// that the workspace was removed meanwhile. The next backup succeeds without it.
func testBackupPurgeBeforeOpen(t *testing.T, r *blobDeleteRig) {
	t.Helper()

	w, keys := r.seedWorkspace(t)
	close(r.gate.release)

	r.beforeStates = func() {
		r.beforeStates = nil
		r.purgeWorkspace(t, w)
	}

	row := r.failedBackup(t)
	r.requireCause(t, row, backup.CauseDataRemoved, w.ID.String(), "was removed while the backup ran", "again")
	r.requireInFullBackup(t, keys, 0)
}

// testBackupDamagedState damages the bytes of the state of a deleted workspace
// at the start, in the middle and at the end. In each case the text of the failed
// backup names the workspace, and the backup succeeds after the repair.
func testBackupDamagedState(t *testing.T, r *blobDeleteRig) {
	t.Helper()

	w, _ := r.seedWorkspace(t)

	// The state has more than one sealed chunk, so the middle and the end fail
	// at a read and not at the open.
	r.pushState(t, w, 2, `{"v":2,"pad":"`+strings.Repeat("x", 1<<20)+`"}`)

	keys := r.liveKeys(t)
	r.softDeleteWorkspace(t, w)
	close(r.gate.release)

	largest := slices.MaxFunc(keys, func(a, b blob.Key) int { return len(r.bytesOf(t, a)) - len(r.bytesOf(t, b)) })
	good := r.bytesOf(t, largest)

	for _, at := range []struct {
		name   string
		offset int
	}{
		{name: "start", offset: 0}, {name: "middle", offset: len(good) / 2}, {name: "end", offset: len(good) - 1},
	} {
		damaged := slices.Clone(good)
		damaged[at.offset] ^= 0xff
		r.overwrite(t, largest, damaged)

		row := r.failedBackup(t)
		t.Logf("damage at the %s: %s", at.name, row.Error)
		r.requireCause(t, row, backup.CauseStateUnreadable, `deleted workspace "network"`, `namespace "acme"`)
	}

	r.overwrite(t, largest, good)
	r.requireInFullBackup(t, keys, len(keys))
}

// testBackupDeletedWorkspaceVersions backs up a deleted workspace with several
// versions, one of them from a rollback and one that the client encrypted. Then
// a blob is missing: the backup fails and names the workspace.
func testBackupDeletedWorkspaceVersions(t *testing.T, r *blobDeleteRig) {
	t.Helper()

	ctx := t.Context()
	w, _ := r.seedWorkspace(t)

	first, err := r.workspaces.Current(ctx, w.ID)
	if err != nil {
		t.Fatalf("read the first version: %v", err)
	}

	r.pushState(t, w, 2, `{"v":2}`)
	r.pushState(t, w, 3, clientEncryptedState)

	_, err = r.workspaces.Restore(
		ctx,
		w.ID,
		first.ID,
		"alice",
		r.blobDeleteEntry("unit:write", "opentofu:acme/network"),
	)
	if err != nil {
		t.Fatalf("roll back to the first version: %v", err)
	}

	keys := r.liveKeys(t)

	const versions = 4
	if len(keys) != versions {
		t.Fatalf("state blobs = %d, want %d", len(keys), versions)
	}

	r.softDeleteWorkspace(t, w)
	close(r.gate.release)
	r.requireInFullBackup(t, keys, len(keys))

	if err := os.Remove(filepath.Join(r.liveDir, filepath.FromSlash(keys[0].String()))); err != nil {
		t.Fatalf("remove a blob: %v", err)
	}

	row := r.failedBackup(t)
	r.requireCause(t, row, backup.CauseBlobMissing, keys[0].String(), `deleted workspace "network"`, `namespace "acme"`)
}

// pushState stores content as the state version serial of w.
func (r *blobDeleteRig) pushState(t *testing.T, w workspace.Workspace, serial int64, content string) {
	t.Helper()

	if _, err := r.workspaces.Lock(t.Context(), w.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock workspace: %v", err)
	}

	pushThrough(t, r.workspaces, w.ID, serial, content)

	if _, err := r.workspaces.Unlock(t.Context(), w.ID, "alice"); err != nil {
		t.Fatalf("unlock workspace: %v", err)
	}
}

// liveKeys returns the keys of the live blob store.
func (r *blobDeleteRig) liveKeys(t *testing.T) []blob.Key {
	t.Helper()

	var keys []blob.Key

	err := blob.Walk(t.Context(), r.live, "", func(obj blob.Object) error {
		keys = append(keys, obj.Key)

		return nil
	})
	if err != nil {
		t.Fatalf("list the live blobs: %v", err)
	}

	return keys
}

// bytesOf reads the stored bytes of key.
func (r *blobDeleteRig) bytesOf(t *testing.T, key blob.Key) []byte {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(r.liveDir, filepath.FromSlash(key.String())))
	if err != nil {
		t.Fatalf("read blob %s: %v", key, err)
	}

	return raw
}

// overwrite replaces the stored bytes of key, which the port does not allow.
func (r *blobDeleteRig) overwrite(t *testing.T, key blob.Key, raw []byte) {
	t.Helper()

	path := filepath.Join(r.liveDir, filepath.FromSlash(key.String()))
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove blob %s: %v", key, err)
	}

	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write blob %s: %v", key, err)
	}
}
