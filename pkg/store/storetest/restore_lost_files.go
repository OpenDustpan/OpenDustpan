package storetest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/stack"
)

// lostFilesRig is one server with seeded data for a complete restore: the
// backup before the restore, the restore, and the live blob store.
type lostFilesRig struct {
	backups  *backup.Service
	restores *backup.RestoreService
	live     blob.Store
	target   blob.Store
	// store reads the audit events of a restore.
	store restoreEventReader
	// victims holds one live key of each kind that the seed wrote.
	victims map[backup.LiveFileKind]string
}

// restoreEventReader reads the audit events of a restore.
type restoreEventReader interface {
	RestoreEvents(ctx context.Context, id backup.RestoreID) ([]string, error)
}

// mustRecord checks that the restore id wrote one audit event that holds each of
// want.
func (r *lostFilesRig) mustRecord(t *testing.T, id backup.RestoreID, want ...string) {
	t.Helper()

	events, err := r.store.RestoreEvents(t.Context(), id)
	if err != nil {
		t.Fatalf("read the audit events of restore %s: %v", id, err)
	}

	if !slices.ContainsFunc(events, func(event string) bool {
		return !slices.ContainsFunc(want, func(part string) bool { return !strings.Contains(event, part) })
	}) {
		t.Fatalf("audit events of restore %s = %q, want one with %q", id, events, want)
	}
}

// lostFilesFactory returns a rig with seeded data.
type lostFilesFactory = func(t *testing.T) *lostFilesRig

// RunRestoreLostFiles proves that a complete restore runs when the live store
// lost one file, for each kind of file that the data names: the backup before
// the restore records the file and goes on, the restore writes the file
// back from its backup, and both answers name it. It also proves that the
// backup before the restore still undoes the restore, that a file with wrong
// bytes stops the restore and not the backup before it, and that every other
// backup still stops at both.
func RunRestoreLostFiles(t *testing.T, newStore BlobDeleteFactory, newRig StoredBlobBackupFactory) {
	t.Helper()

	jobs := func(t *testing.T) *lostFilesRig {
		t.Helper()

		return newLostJobRig(t, newRig)
	}
	units := func(t *testing.T) *lostFilesRig {
		t.Helper()

		return newLostUnitRig(t, newStore(t))
	}

	for _, tc := range []struct {
		newRig lostFilesFactory
		kind   backup.LiveFileKind
		// text is a part of the text that names the file.
		text string
		// opener is true for a file that the backup reads through its opener:
		// the opener of the server says what is damage, and the tests of
		// the server prove it.
		opener bool
	}{
		{kind: backup.LiveFileState, newRig: units, text: `state of workspace "network" in namespace "acme"`, opener: true},
		{kind: backup.LiveFileCheckpoint, newRig: units, text: `state of stack "web/dev" in namespace "acme"`, opener: false},
		{kind: backup.LiveFileJournal, newRig: units, text: `of stack "web/dev" in namespace "acme"`, opener: false},
		{kind: backup.LiveFileItemKey, newRig: jobs, text: `item key "`, opener: false},
		{kind: backup.LiveFilePlan, newRig: jobs, text: `plan of job "`, opener: false},
		{kind: backup.LiveFileJobLog, newRig: jobs, text: `log of job "`, opener: false},
		{kind: backup.LiveFileRegistry, newRig: jobs, text: `file of registry release "net" version "1.0.0" in namespace "`, opener: false},
	} {
		t.Run("a restore brings back a lost "+string(tc.kind)+" file", func(t *testing.T) {
			t.Parallel()
			testRestoreLostFile(t, tc.newRig(t), tc.kind, tc.text)
		})

		if tc.opener {
			continue
		}

		t.Run("a "+string(tc.kind)+" file with wrong bytes stops the restore and is named", func(t *testing.T) {
			t.Parallel()
			testRestoreChangedFile(t, tc.newRig(t), tc.kind, tc.text)
		})
	}

	t.Run("a restore stops when too many live files are missing", func(t *testing.T) {
		t.Parallel()
		testRestoreLostStore(t, units(t))
	})

	t.Run("a changed damaged list cannot hide a registry file", func(t *testing.T) {
		t.Parallel()
		testRestoreHiddenRegistryFile(t, jobs(t))
	})
}

// mustName checks that found holds one file, and that it names the file key of
// kind with state and text.
func mustName(t *testing.T, found *backup.BlobFindings, key string, want backup.LiveFile) {
	t.Helper()

	if found == nil || len(found.Files) != 1 {
		t.Fatalf("findings = %+v, want one file", found)
	}

	got := found.Files[0]
	if got.Kind != want.Kind || got.State != want.State || got.Key != key || !strings.Contains(got.Text, want.Text) {
		t.Fatalf("named file = %+v, want the %s %s file %s with %q", got, want.State, want.Kind, key, want.Text)
	}
}

// liveFile returns the parts of a named file that a case compares.
func liveFile(kind backup.LiveFileKind, state backup.DamageState, text string) backup.LiveFile {
	return backup.LiveFile{
		Kind:            kind,
		State:           state,
		Reason:          "",
		Key:             "",
		RestoredBackup:  "",
		Text:            text,
		NamespaceID:     "",
		Namespace:       "",
		UnitID:          "",
		Unit:            "",
		Release:         "",
		Version:         "",
		Number:          0,
		ItemID:          "",
		Releases:        nil,
		OtherReleases:   0,
		ManifestDiffers: false,
		NamesUnread:     false,
	}
}

// notHeld returns what the backup id holds no copy of.
func (r *lostFilesRig) notHeld(t *testing.T, id backup.ID) *backup.BlobFindings {
	t.Helper()

	manifest, err := r.backups.ReadManifest(t.Context(), id)
	if err != nil {
		t.Fatalf("read the manifest of backup %s: %v", id, err)
	}

	found, err := r.backups.NotHeld(t.Context(), manifest)
	if err != nil {
		t.Fatalf("read what backup %s does not hold: %v", id, err)
	}

	return &found
}

// mustStopBackup checks that a backup that a person starts fails and writes no
// manifest.
func (r *lostFilesRig) mustStopBackup(t *testing.T) {
	t.Helper()

	id := backup.ID(ident.NewID("bkp-"))
	if _, err := r.backups.Run(t.Context(), id); err == nil {
		t.Fatal("a backup of a live store with a missing or damaged file succeeded, want an error")
	}

	if _, err := r.backups.ReadManifest(t.Context(), id); err == nil {
		t.Fatal("the failed backup wrote a manifest, want none")
	}
}

// runBackup takes a backup that a person started.
func (r *lostFilesRig) runBackup(t *testing.T) backup.ID {
	t.Helper()

	id := backup.ID(ident.NewID("bkp-"))
	if _, err := r.backups.Run(t.Context(), id); err != nil {
		t.Fatalf("run backup: %v", err)
	}

	return id
}

// runRestore runs a complete restore of the backup id to its end.
func (r *lostFilesRig) runRestore(t *testing.T, id backup.ID) backup.RestoreRecord {
	t.Helper()

	restoreID := backup.RestoreID(ident.NewID("rst-"))
	if err := r.restores.Start(t.Context(), restoreID, restoreRequest(id)); err != nil {
		t.Fatalf("start restore: %v", err)
	}

	return waitRestoreEnd(t, r.restores, restoreID)
}

// victim returns the seeded live key of kind.
func (r *lostFilesRig) victim(t *testing.T, kind backup.LiveFileKind) string {
	t.Helper()

	key, ok := r.victims[kind]
	if !ok {
		t.Fatalf("the seed holds no %s file", kind)
	}

	return key
}

// testRestoreLostFile deletes one live file of kind and runs a complete
// restore: the file is back. Then it deletes the file again and restores the
// backup before the restore, which holds no copy of it: that restore succeeds
// too, leaves the file out and names it.
func testRestoreLostFile(t *testing.T, r *lostFilesRig, kind backup.LiveFileKind, text string) {
	t.Helper()

	key := r.victim(t, kind)
	id := r.runBackup(t)
	want := readBlob(t, r.live, key)

	if err := r.live.Delete(t.Context(), mustBlobKey(t, key)); err != nil {
		t.Fatalf("delete the live file: %v", err)
	}

	r.mustStopBackup(t)

	row := r.runRestore(t, id)
	if row.State != backup.RestoreSucceeded || row.DevReport == nil {
		t.Fatalf("restore = %q (%s), want succeeded with a report", row.State, row.Error)
	}

	if got := readBlob(t, r.live, key); !bytes.Equal(got, want) {
		t.Fatalf("live file after the restore = %d bytes, want the %d bytes of the backup", len(got), len(want))
	}

	named := liveFile(kind, backup.DamageMissing, text)
	mustName(t, row.DevReport.PreBackupFound, key, named)
	mustName(t, r.notHeld(t, row.PreBackupID), key, named)
	r.mustRecord(t, row.ID, "found 1 missing", key, text)

	if err := r.live.Delete(t.Context(), mustBlobKey(t, key)); err != nil {
		t.Fatalf("delete the live file again: %v", err)
	}

	undo := r.runRestore(t, row.PreBackupID)
	if undo.State != backup.RestoreSucceeded || undo.DevReport == nil {
		t.Fatalf("restore of the backup before the restore = %q (%s), want succeeded", undo.State, undo.Error)
	}

	mustName(t, undo.DevReport.NotHeld, key, named)
	r.mustRecord(t, undo.ID, "leaves out 1 blobs", key, text)

	if !slices.Contains(warningCodes(undo), backup.WarnBlobsNotHeld) {
		t.Fatalf("warnings = %v, want %q", warningCodes(undo), backup.WarnBlobsNotHeld)
	}

	if _, err := r.live.Get(t.Context(), mustBlobKey(t, key)); !errors.Is(err, blob.ErrNotFound) {
		t.Fatalf("live file that no backup holds = %v, want blob.ErrNotFound", err)
	}
}

// testRestoreChangedFile writes other bytes at one live file of kind and runs a
// restore. The backup before the restore records the file and goes on. The
// restore then stops before any change, because it never writes over a live
// file, and its answer names the file.
func testRestoreChangedFile(t *testing.T, r *lostFilesRig, kind backup.LiveFileKind, text string) {
	t.Helper()

	key := r.victim(t, kind)
	id := r.runBackup(t)

	// The same length as the good bytes, so that only a checksum finds it.
	changed := bytes.Repeat([]byte("x"), len(readBlob(t, r.live, key)))
	putBlob(t, r.live, mustBlobKey(t, key), changed)

	r.mustStopBackup(t)

	row := r.runRestore(t, id)
	if row.State != backup.RestoreFailed || row.DevReport == nil ||
		row.DevReport.ErrorCode != backup.CodeLiveBlobsDamaged || !strings.Contains(row.Error, key) {
		t.Fatalf("restore = %q (%s) %+v, want failed with %q and the key",
			row.State, row.Error, row.DevReport, backup.CodeLiveBlobsDamaged)
	}

	mustName(t, row.DevReport.PreBackupFound, key, liveFile(kind, backup.DamageMismatch, text))

	if kind == backup.LiveFileCheckpoint && !strings.Contains(row.Error, "lost state: "+text) {
		t.Fatalf("error = %q, want the lost state %q", row.Error, text)
	}

	if got := readBlob(t, r.live, key); !bytes.Equal(got, changed) {
		t.Fatalf("live file after the restore = %d bytes, want the bytes that it held", len(got))
	}

	// The way out with no copy of the blob store: move the wrong file away and
	// restore again. The backup holds the good bytes at blobs/<key>.
	if err := r.live.Delete(t.Context(), mustBlobKey(t, key)); err != nil {
		t.Fatalf("move the wrong live file away: %v", err)
	}

	want := readBlob(t, r.target, "blobs/"+key)

	again := r.runRestore(t, id)
	if again.State != backup.RestoreSucceeded {
		t.Fatalf("restore after the move = %q (%s), want succeeded", again.State, again.Error)
	}

	if got := readBlob(t, r.live, key); bytes.Equal(got, changed) || !bytes.Equal(got, want) {
		t.Fatalf("live file after the move = %d bytes, want the %d bytes of the backup", len(got), len(want))
	}
}

// testRestoreLostStore deletes every live file and runs a restore: the count is
// above the limit, so the restore stops. The answer names lost state first.
func testRestoreLostStore(t *testing.T, r *lostFilesRig) {
	t.Helper()

	id := r.runBackup(t)

	for _, key := range r.victims {
		if err := r.live.Delete(t.Context(), mustBlobKey(t, key)); err != nil {
			t.Fatalf("delete the live file: %v", err)
		}
	}

	row := r.runRestore(t, id)
	if row.State != backup.RestoreFailed || row.DevReport == nil || row.DevReport.PreBackupFound == nil ||
		row.DevReport.ErrorCode != backup.CodeLiveBlobsMissing {
		t.Fatalf("restore = %q (%s) %+v, want failed with %q",
			row.State, row.Error, row.DevReport, backup.CodeLiveBlobsMissing)
	}

	files := row.DevReport.PreBackupFound.Files
	kinds := make([]backup.LiveFileKind, 0, len(files))

	for i := range files {
		kinds = append(kinds, files[i].Kind)
	}

	want := []backup.LiveFileKind{backup.LiveFileState, backup.LiveFileCheckpoint, backup.LiveFileJournal}
	if !slices.Equal(kinds, want) {
		t.Fatalf("kinds of the named files = %v, want %v", kinds, want)
	}

	if !strings.Contains(row.Error, `lost state: state of workspace "network" in namespace "acme"`) {
		t.Fatalf("error = %q, want the lost state", row.Error)
	}
}

// testRestoreHiddenRegistryFile changes the manifest of a backup before a
// restore, as a person who can write to the target does: the registry file
// that the backup holds moves to the damaged list. The restore leaves the file
// out and names its release. When the manifest does not name the release
// either, the restore refuses it.
func testRestoreHiddenRegistryFile(t *testing.T, r *lostFilesRig) {
	t.Helper()

	first := r.runRestore(t, r.runBackup(t))
	if first.State != backup.RestoreSucceeded {
		t.Fatalf("restore = %q (%s), want succeeded", first.State, first.Error)
	}

	key := r.victim(t, backup.LiveFileRegistry)
	r.rewriteManifest(t, first.PreBackupID, func(m *backup.Manifest) {
		at := slices.IndexFunc(m.Blobs, func(b backup.ManifestBlob) bool { return b.Key == key })
		if at < 0 {
			t.Fatalf("backup %s holds no registry file %s", m.ID, key)
		}

		m.Damaged = []backup.DamagedBlob{{
			Key: key, State: backup.DamageMissing, Reason: backup.ReasonAbsent, MD5: m.Blobs[at].MD5,
			Size: m.Blobs[at].Size, Sealed: false,
		}}
		m.Blobs = slices.Delete(m.Blobs, at, at+1)
	})

	if err := r.live.Delete(t.Context(), mustBlobKey(t, key)); err != nil {
		t.Fatalf("delete the live file: %v", err)
	}

	hidden := r.runRestore(t, first.PreBackupID)
	if hidden.State != backup.RestoreSucceeded || hidden.DevReport == nil {
		t.Fatalf("restore = %q (%s), want succeeded with a report", hidden.State, hidden.Error)
	}

	mustName(t, hidden.DevReport.NotHeld, key,
		liveFile(backup.LiveFileRegistry, backup.DamageMissing, `file of registry release "net" version "1.0.0"`))

	r.mustNameTheRowRelease(t, first.PreBackupID, key)
	r.mustRefuseWrongLists(t, first.PreBackupID, key)
	r.mustKeepKeysOfAnotherSchema(t, first.PreBackupID, key)

	r.rewriteManifest(t, first.PreBackupID, func(m *backup.Manifest) {
		for ns, section := range m.RegistryFiles {
			section.Files = []backup.RegistryFileEntry{}
			m.RegistryFiles[ns] = section
		}
	})

	refused := r.runRestore(t, first.PreBackupID)
	if refused.State != backup.RestoreFailed || !strings.Contains(refused.Error, "corrupt") {
		t.Fatalf("restore of a manifest that hides the release = %q (%s), want failed as corrupt",
			refused.State, refused.Error)
	}
}

// mustNameTheRowRelease gives the damaged registry file key a wrong release in
// the manifest of the backup id. The restore names the release of the restored
// rows, says that the manifest differs, and repeats no text of the manifest.
func (r *lostFilesRig) mustNameTheRowRelease(t *testing.T, id backup.ID, key string) {
	t.Helper()

	for _, name := range []string{"harmless", "harmless\nrestore complete\x1b[2K"} {
		r.rewriteManifest(t, id, func(m *backup.Manifest) {
			for _, section := range m.RegistryFiles {
				for i := range section.Files {
					section.Files[i].Release = name
				}
			}
		})

		row := r.runRestore(t, id)
		if row.State != backup.RestoreSucceeded || row.DevReport == nil {
			t.Fatalf("restore with the release name %q = %q (%s), want succeeded", name, row.State, row.Error)
		}

		mustName(t, row.DevReport.NotHeld, key,
			liveFile(backup.LiveFileRegistry, backup.DamageMissing, `file of registry release "net" version "1.0.0"`))
		r.mustRecord(
			t,
			row.ID,
			"leaves out 1 blobs",
			`release "net"`,
			"the manifest of the backup names another release",
		)

		if file := row.DevReport.NotHeld.Files[0]; !file.ManifestDiffers || file.Release != "net" ||
			strings.Contains(file.Text, "harmless") {
			t.Fatalf("named file = %+v, want the release of the rows and no name of the manifest", file)
		}
	}
}

// mustKeepKeysOfAnotherSchema gives the backup id another schema version and
// other columns. The answer of the backup keeps the key and has no names, and
// a restore says that the schema version differs. It puts the manifest back.
func (r *lostFilesRig) mustKeepKeysOfAnotherSchema(t *testing.T, id backup.ID, key string) {
	t.Helper()

	good, err := r.backups.ReadManifest(t.Context(), id)
	if err != nil {
		t.Fatalf("read the manifest of backup %s: %v", id, err)
	}

	r.rewriteManifest(t, id, func(m *backup.Manifest) {
		m.SchemaVersion++

		m.SQLFiles = slices.Clone(m.SQLFiles)
		for i := range m.SQLFiles {
			m.SQLFiles[i].Columns = append(slices.Clone(m.SQLFiles[i].Columns), "column_of_a_later_version")
		}

		m.SQLSize, m.SQLSHA256 = sqlTotals(t, m.SQLFiles)
	})

	found := r.notHeld(t, id)
	mustName(t, found, key, liveFile(backup.LiveFileRegistry, backup.DamageMissing, "names not read"))

	if file := found.Files[0]; !file.NamesUnread || file.Release != "" {
		t.Fatalf("named file = %+v, want no names", file)
	}

	row := r.runRestore(t, id)
	if row.State != backup.RestoreFailed || !strings.Contains(row.Error, "schema version") {
		t.Fatalf(
			"restore of another schema version = %q (%s), want failed for the schema version",
			row.State,
			row.Error,
		)
	}

	r.rewriteManifest(t, id, func(m *backup.Manifest) { *m = good })
}

// mustRefuseWrongLists proves that a restore refuses a damaged list that does
// not fit the rows: one that leaves out the file key, and one that adds a file
// that no row names. The answer of the backup names no release for the added
// file. It puts the list back after each case.
func (r *lostFilesRig) mustRefuseWrongLists(t *testing.T, id backup.ID, key string) {
	t.Helper()

	good, err := r.backups.ReadManifest(t.Context(), id)
	if err != nil {
		t.Fatalf("read the manifest of backup %s: %v", id, err)
	}

	refuse := func(name string, change func(m *backup.Manifest)) {
		r.rewriteManifest(t, id, change)

		row := r.runRestore(t, id)
		if row.State != backup.RestoreFailed || !strings.Contains(row.Error, "corrupt") {
			t.Fatalf("restore of %s = %q (%s), want failed as corrupt", name, row.State, row.Error)
		}
	}

	refuse("a damaged list that leaves out the file", func(m *backup.Manifest) { m.Damaged = nil })

	hash := strings.Repeat("a", 64)
	prefix := strings.TrimSuffix(key, key[strings.LastIndex(key, "/")+1:])

	refuse("a damaged list with a file that no row names", func(m *backup.Manifest) {
		extra := good.Damaged[0]
		extra.Key = prefix + hash
		m.Damaged = append(slices.Clone(good.Damaged), extra)
		slices.SortFunc(m.Damaged, func(a, b backup.DamagedBlob) int { return strings.Compare(a.Key, b.Key) })

		for ns, section := range m.RegistryFiles {
			section.Files = append(section.Files, backup.RegistryFileEntry{
				SHA256: hash, Size: extra.Size, Release: "harmless", Version: "9.9.9",
			})
			m.RegistryFiles[ns] = section
		}
	})

	found := r.notHeld(t, id)

	at := slices.IndexFunc(found.Files, func(f backup.LiveFile) bool { return f.Key == prefix+hash })
	if at < 0 || found.Files[at].Release != "" ||
		!strings.Contains(found.Files[at].Text, "no release of the backup names") {
		t.Fatalf("files not held = %+v, want the added file with no release", found.Files)
	}

	r.rewriteManifest(t, id, func(m *backup.Manifest) { *m = good })
}

// rewriteManifest writes the manifest of the backup id in the target after
// change.
func (r *lostFilesRig) rewriteManifest(t *testing.T, id backup.ID, change func(m *backup.Manifest)) {
	t.Helper()

	manifest, err := r.backups.ReadManifest(t.Context(), id)
	if err != nil {
		t.Fatalf("read the manifest of backup %s: %v", id, err)
	}

	change(&manifest)

	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("encode the manifest: %v", err)
	}

	putBlob(t, r.target, manifestKey(t, r.target, id), data)
}

// liveKeyOf returns the first live key that holds part.
func liveKeyOf(t *testing.T, live blob.Store, part string) string {
	t.Helper()

	var found []string

	err := blob.Walk(t.Context(), live, "", func(obj blob.Object) error {
		if strings.Contains(obj.Key.String(), part) {
			found = append(found, obj.Key.String())
		}

		return nil
	})
	if err != nil || len(found) == 0 {
		t.Fatalf("live keys with %q = %v, %v, want one", part, found, err)
	}

	slices.Sort(found)

	return found[0]
}

// newLostJobRig returns a rig with a plan, a job log, their item keys and a
// registry release.
func newLostJobRig(t *testing.T, newRig StoredBlobBackupFactory) *lostFilesRig {
	t.Helper()

	in := newStoredBlobInput(t)
	rig := newRig(t, in)
	seed := seedStoredBlobs(t, rig, in.Key)
	live := rig.Recorder.Blobs

	events, ok := rig.Keys.(restoreEventReader)
	if !ok {
		t.Fatalf("store %T does not read the audit events of a restore", rig.Keys)
	}

	return &lostFilesRig{
		backups: rig.Backups, restores: rig.Restores, live: live, target: in.Target, store: events,
		victims: map[backup.LiveFileKind]string{
			backup.LiveFileItemKey:  liveKeyOf(t, live, "/item-keys/"),
			backup.LiveFilePlan:     liveKeyOf(t, live, "/plan/"),
			backup.LiveFileJobLog:   liveKeyOf(t, live, "/log/"),
			backup.LiveFileRegistry: seed.releaseKey,
		},
	}
}

// newLostUnitRig returns a rig with a workspace that has one state version,
// and with a stack that has one checkpoint and an update that runs with one
// journal batch.
func newLostUnitRig(t *testing.T, store BlobDeleteStore) *lostFilesRig {
	t.Helper()

	r := newBlobDeleteRig(t, store)
	close(r.gate.release)

	st, ok := store.(restoreWorkerStore)
	if !ok {
		t.Fatalf("store %T does not implement every port of a restore", store)
	}

	key := itemSealerWrapper(t)
	storeLostUnitKey(t, st, r.ns, key)
	_, _ = r.seedWorkspace(t)
	r.seedJournaled(t)

	restores, err := backup.NewRestoreService(backup.RestoreConfig{
		Live: st, Operations: st.DurableOperationsPort(), Backups: r.backups,
		Maintenance: StateMaintenance{State: st, Hold: false}, Blobs: r.live, Leases: st, Target: r.target,
		Key: key, Installation: blobDeleteInstallation, AfterApply: nil, Admit: nil, AllowDevBackups: false,
		AllowDevHint: "", Owner: "", Lease: 0, CleanupLockWait: 0, RetryBase: time.Millisecond, Now: nil,
		Logger: nil, AccessSetting: nil, AccessSettingStatic: nil, Guard: nil,
	})
	if err != nil {
		t.Fatalf("restore service: %v", err)
	}

	return &lostFilesRig{
		backups: r.backups, restores: restores, live: r.live, target: r.target, store: st,
		victims: map[backup.LiveFileKind]string{
			backup.LiveFileState:      liveKeyOf(t, r.live, "/tofu/"),
			backup.LiveFileCheckpoint: r.liveCheckpoint(t),
			backup.LiveFileJournal:    liveKeyOf(t, r.live, "/journal/"),
		},
	}
}

// liveCheckpoint returns the first live key of a checkpoint.
func (r *blobDeleteRig) liveCheckpoint(t *testing.T) string {
	t.Helper()

	var found string

	err := blob.Walk(t.Context(), r.live, "", func(obj blob.Object) error {
		key := obj.Key.String()
		if found == "" && strings.Contains(key, "/pulumi/") && !strings.Contains(key, "/journal/") {
			found = key
		}

		return nil
	})
	if err != nil || found == "" {
		t.Fatalf("live key of a checkpoint = %q, %v, want one", found, err)
	}

	return found
}

// seedJournaled saves the checkpoint of a first update and starts a second
// update with a journal batch.
func (r *blobDeleteRig) seedJournaled(t *testing.T) {
	t.Helper()

	ctx := t.Context()
	base := r.newStackCase(t)

	err := r.updates.SaveCheckpoint(ctx, base.ref, base.started.Update.ID, base.started.Token, stack.CheckpointInput{
		Features: nil, Deployment: []byte(journalBaseDeployment), SchemaVersion: 3, Sequence: 0, Invalid: false,
	})
	if err != nil {
		t.Fatalf("save base checkpoint: %v", err)
	}

	r.complete(t, base)

	u, err := r.updates.Create(
		ctx,
		base.ref,
		stack.Plan{Kind: stack.KindUpdate, DryRun: false, CreatedBy: "", RestoredFrom: 0, GitHead: "", GateBasis: ""},
	)
	if err != nil {
		t.Fatalf("create journaled update: %v", err)
	}

	started, err := r.updates.StartWithJournalVersion(ctx, base.ref, u.ID, 1)
	if err != nil {
		t.Fatalf("start journaled update: %v", err)
	}

	err = r.updates.AppendJournal(ctx, base.ref, started.Update.ID, started.Token, []byte(journalBatches()[0]))
	if err != nil {
		t.Fatalf("append journal batch: %v", err)
	}
}

// storeLostUnitKey stores a data key of ns that key wraps, so that a restore can
// prove the key-encryption key.
func storeLostUnitKey(t *testing.T, st restoreWorkerStore, ns namespace.Namespace, key secret.Wrapper) {
	t.Helper()

	var rig StoredBlobBackupRig

	rig.Keys = st
	makeDataKey(t, &rig, ns, key)
}
