package storetest

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/secret"
)

// restoreItemKeyCases are the cases of a restore of a backup whose
// key-encryption key wraps item keys and no data key. An item key that the
// server cannot open after the restore is lost history, so the restore needs
// the key of each record, whatever the manifest lists.
func restoreItemKeyCases() []restoreCase {
	return []restoreCase{
		{
			name: "a restore of a backup with item keys only succeeds with their key",
			test: testWorkerItemKeysOnly,
		},
		{
			name: "a restore of a backup with item keys only refuses another key and changes nothing",
			test: testWorkerItemKeysOnlyRefused,
		},
		{
			name: "a restore refuses the wrapper of an item key that the manifest leaves out",
			test: testWorkerManifestWithoutItemKey,
		},
		{
			name: "a restore refuses a key that does not open the item key blob of the backup",
			test: testWorkerItemKeyBlobOfAnotherKey,
		},
	}
}

// randomWrapper returns a built-in wrapper with a new random key.
func randomWrapper(t *testing.T) *secret.BuiltinWrapper {
	t.Helper()

	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("key-encryption key: %v", err)
	}

	wrapper, err := secret.NewBuiltinWrapper(key)
	if err != nil {
		t.Fatalf("wrapper: %v", err)
	}

	return wrapper
}

// restoreWithKey runs a restore of the backup of the rig on a server that
// holds key, to its end.
func (r *workerRig) restoreWithKey(t *testing.T, key secret.Wrapper) backup.RestoreRecord {
	t.Helper()

	r.key = key
	a := r.service(
		t,
		workerService{owner: "instance-a", ops: nil, live: nil, maint: nil, blobs: nil, lockWait: 0, afterApply: nil},
	)

	return r.driveToEnd(t, a, r.start(t, a, false, false))
}

// mustRefuseKeys proves that row failed because the server does not hold the
// key of each ID of missing: its text names each one and the setting of the
// key, and the live data and the maintenance mode are as before.
func (r *workerRig) mustRefuseKeys(t *testing.T, row backup.RestoreRecord, missing ...string) {
	t.Helper()

	if row.State != backup.RestoreFailed {
		t.Fatalf("restore = %q, want failed: the restored item keys do not open", row.State)
	}

	for _, want := range append(slices.Clone(missing), "DUSTPAN_KEY_ENCRYPTION_KEY") {
		if !strings.Contains(row.Error, want) {
			t.Errorf("restore error %q does not name %q", row.Error, want)
		}
	}

	r.mustUnchanged(t)
	mustState(t, r.st, maintenance.StateNormal)

	if areas := r.areasOf(t, row.ID); len(areas) != 0 {
		t.Errorf("staging areas of the refused restore = %v, want none", areas)
	}
}

// editManifest changes the manifest of the backup of the rig.
func (r *workerRig) editManifest(t *testing.T, edit func(m *backup.Manifest)) {
	t.Helper()

	key := manifestKey(t, r.target, r.backupID)

	var manifest backup.Manifest
	if err := json.Unmarshal(readBlob(t, r.target, key.String()), &manifest); err != nil {
		t.Fatalf("decode the manifest: %v", err)
	}

	edit(&manifest)

	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("encode the manifest: %v", err)
	}

	putBlob(t, r.target, key, data)
}

func testWorkerItemKeysOnly(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRigOf(t, newStore, seedItemKeysOnly)

	if row := r.restoreWithKey(t, r.key); row.State != backup.RestoreSucceeded {
		t.Fatalf("restore with the key of the backup = %q (%s), want succeeded", row.State, row.Error)
	}

	sealer, _ := itemKeySealerOf(
		t, &ItemKeyBackupRig{Store: r.st, Backups: nil, Restores: nil, Live: r.live.Store}, r.key,
	)

	got, err := openAll(t, sealer, r.seed.liveRef, r.seed.binding, r.seed.sealedOfLive)
	if err != nil || !bytes.Equal(got, r.seed.plain) {
		t.Fatalf("open the restored content = %q, %v, want %q", got, err, r.seed.plain)
	}
}

func testWorkerItemKeysOnlyRefused(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRigOf(t, newStore, seedItemKeysOnly)
	id := r.key.ID()

	r.mustRefuseKeys(t, r.restoreWithKey(t, randomWrapper(t)), id)
	r.mustRefuseKeys(t, r.restoreWithKey(t, nil), id)
}

func testWorkerManifestWithoutItemKey(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	// The manifest lists no wrapper, as a backup of a PostgreSQL store with
	// item keys only did.
	r := newWorkerRigOf(t, newStore, seedItemKeysOnly)
	id := r.key.ID()

	r.editManifest(t, func(m *backup.Manifest) { m.WrapperIDs = []string{} })
	r.mustRefuseKeys(t, r.restoreWithKey(t, randomWrapper(t)), id)
	r.mustRefuseKeys(t, r.restoreWithKey(t, nil), id)

	// The manifest lists the wrapper of the data key, and leaves out the
	// wrapper of an item key.
	r = newWorkerRigOf(t, newStore, seedDataAndItemKeys)

	other := randomWrapper(t)
	r.addItemKeyOf(t, other)
	r.editManifest(t, func(m *backup.Manifest) { m.WrapperIDs = []string{r.key.ID()} })
	r.mustRefuseKeys(t, r.restoreWithKey(t, r.key), other.ID())
}

func testWorkerItemKeyBlobOfAnotherKey(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRigOf(t, newStore, seedItemKeysOnly)

	// The wrapper has the ID of the key and other key bytes.
	r.mustRefuseKeys(t, r.restoreWithKey(t, renamedWrapper{Wrapper: randomWrapper(t), id: r.key.ID()}))
}

// renamedWrapper is a wrapper that gives the ID of another one.
type renamedWrapper struct {
	secret.Wrapper

	id string
}

// ID implements secret.Wrapper.
func (w renamedWrapper) ID() string { return w.id }

// addItemKeyOf makes an item key of wrapper in the live store of the rig, and
// takes the backup of the rig again.
func (r *workerRig) addItemKeyOf(t *testing.T, wrapper secret.Wrapper) {
	t.Helper()

	source := &ItemKeyBackupRig{Store: r.st, Backups: nil, Restores: nil, Live: r.live.Store}

	ns, err := r.st.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("get namespace acme: %v", err)
	}

	sealer, _ := itemKeySealerOf(t, source, wrapper)
	newItemKeyIn(t, source, sealer, ns, mustItemRef(t, r.seed.liveRef.Scope, "pln-other"))
	r.takeBackup(t)
}
