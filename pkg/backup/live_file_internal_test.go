package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
)

// TestLiveFilesNamesStateFirst proves the order and the bound of the named
// files, and that a hostile name of the data stays inside its quotes: 120
// files of a release come first in key order, and the lost state still leads.
func TestLiveFilesNamesStateFirst(t *testing.T) {
	t.Parallel()

	f := newJobsFixture(t, nil)
	f.writeFixtureTable(t, "workspaces", []map[string]any{
		{"id": "ws-1", "namespace": "acme", "name": "net\n\"x"},
	})
	f.writeFixtureTable(
		t,
		"state_versions",
		[]map[string]any{{"id": "sv-1", "workspace_id": "ws-1", "serial": int64(7)}},
	)

	f.writeFixtureTable(t, "registry_releases", nil)

	root := "namespaces/" + f.nsID + "/"
	for i := range 120 {
		f.manifest.Damaged = append(
			f.manifest.Damaged,
			entryOf(root+fmt.Sprintf("registry/sha256/%064x", i), DamageMissing),
		)
	}

	f.manifest.Damaged = append(f.manifest.Damaged,
		entryOf(root+"tofu/ws-1/sv-1/a1", DamageMismatch), entryOf(root+"tofu/ws-gone/sv-gone/a1", DamageMissing),
		entryOf(root+"new-family/x", DamageMissing))

	files, err := liveFilesOf(t.Context(), f.open, f.manifest)
	if err != nil {
		t.Fatalf("liveFilesOf = %v", err)
	}

	if len(files) != MaxReportedLiveFiles {
		t.Fatalf("named files = %d, want %d", len(files), MaxReportedLiveFiles)
	}

	want := []string{
		`state of workspace "ws-gone" in namespace "acme", version sv-gone (serial 0)`,
		`state of workspace "net?\"x" in namespace "acme", version sv-1 (serial 7)`,
	}
	for i, text := range want {
		if files[i].Text != text {
			t.Errorf("file %d = %q, want %q", i, files[i].Text, text)
		}
	}

	if files[2].Kind != LiveFileRegistry {
		t.Errorf("file 2 = %+v, want a file of a release", files[2])
	}
}

// failDelete is a blob store that cannot delete.
type failDelete struct {
	*mapStore
}

func (failDelete) Delete(context.Context, blob.Key) error { return errThrottled }

// badRegistryFile returns the key of a registry file whose content hash is not
// the one of wantBytes, and the section that names it.
func badRegistryFile() (string, map[string][]RegistryFileEntry) {
	const ns = "ns-aaaaaaaaaaaaaaaaaaaa"

	sum := sha256.Sum256([]byte("other bytes"))
	hash := hex.EncodeToString(sum[:])

	return "namespaces/" + ns + "/registry/sha256/" + hash, map[string][]RegistryFileEntry{
		ns: {{SHA256: hash, Size: 1, Release: "net", Version: "1.0.0"}},
	}
}

// TestBackupCopyBlobsChecksTheContentKeyOfARegistryFile sends a registry file
// whose bytes match the size and the MD5 of its row and not the SHA-256 of its
// key, so that only the check of the content key finds it. A backup before a
// restore records it, any other backup stops, and neither leaves the bad copy
// in the target.
func TestBackupCopyBlobsChecksTheContentKeyOfARegistryFile(t *testing.T) {
	t.Parallel()

	key, sections := badRegistryFile()

	for _, sealed := range []bool{false, true} {
		source, target := newMapStore(true, nil), newMapStore(true, nil)
		source.objects[key] = wantBytes()
		ref := blobRef(key, wantBytes(), sealed)
		s := backupService(source, target, fakeOpener{source: source, err: nil})

		copied, entries, err := s.copyBlobs(t.Context(), []BlobRef{ref}, recordDamage, sections)
		if err != nil {
			t.Fatalf("sealed %t: copyBlobs = %v", sealed, err)
		}

		want := damagedEntry(ref, DamageMismatch, ReasonChecksum)
		if !slices.Equal(entries, []DamagedBlob{want}) || len(slices.Collect(copied.all())) != 0 {
			t.Fatalf("sealed %t: damaged = %+v, want %+v and no copy", sealed, entries, want)
		}

		if _, ok := target.objects["blobs/"+key]; ok {
			t.Fatalf("sealed %t: the target holds the bad copy", sealed)
		}

		_, _, err = s.copyBlobs(t.Context(), []BlobRef{ref}, stopAtDamage, sections)
		if err == nil || !errors.Is(err, ErrCorrupt) ||
			!strings.Contains(err.Error(), `release "net" version "1.0.0"`) {
			t.Fatalf("sealed %t: copyBlobs of another backup = %v, want the release and ErrCorrupt", sealed, err)
		}
	}
}

// TestBackupKeepsACopyThatItDidNotWrite proves that a bad live registry file
// deletes no copy that the target held before, and that a bad copy which cannot
// be deleted stops the backup.
func TestBackupKeepsACopyThatItDidNotWrite(t *testing.T) {
	t.Parallel()

	key, sections := badRegistryFile()

	for _, sealed := range []bool{false, true} {
		source, target := newMapStore(true, nil), newMapStore(true, nil)
		source.objects[key] = wantBytes()
		target.objects["blobs/"+key] = []byte("other bytes")
		s := backupService(source, target, fakeOpener{source: source, err: nil})
		refs := []BlobRef{blobRef(key, wantBytes(), sealed)}

		if _, _, err := s.copyBlobs(t.Context(), refs, recordDamage, sections); err != nil {
			t.Fatalf("sealed %t: copyBlobs over a kept copy = %v", sealed, err)
		}

		if string(target.objects["blobs/"+key]) != "other bytes" {
			t.Fatalf("sealed %t: the backup deleted a copy that it did not write", sealed)
		}
	}

	source := newMapStore(true, nil)
	source.objects[key] = wantBytes()
	s := backupService(source, failDelete{mapStore: newMapStore(true, nil)}, nil)

	_, _, err := s.copyBlobs(t.Context(), []BlobRef{blobRef(key, wantBytes(), false)}, recordDamage, sections)
	if err == nil || !errors.Is(err, errThrottled) {
		t.Fatalf("copyBlobs with a bad copy that stays = %v, want the error of the delete", err)
	}
}

// TestCheckDamagedRegistryFiles proves that a damaged list names a registry file
// only together with its release.
func TestCheckDamagedRegistryFiles(t *testing.T) {
	t.Parallel()

	const ns = "ns-aaaaaaaaaaaaaaaaaaaa"

	hash := strings.Repeat("a", 64)
	manifest := testManifest(t, nil, []DamagedBlob{entryOf("namespaces/"+ns+"/registry/sha256/"+hash, DamageMissing)})

	if err := checkDamagedRegistryFiles(manifest); err == nil || !errors.Is(err, errUnnamedRegistryFile) {
		t.Fatalf("a damaged file with no release = %v, want errUnnamedRegistryFile", err)
	}

	if err := checkDamagedList(manifest); err == nil || !errors.Is(err, errUnnamedRegistryFile) {
		t.Fatalf("a damaged list with that file = %v, want errUnnamedRegistryFile", err)
	}

	entry := RegistryFileEntry{SHA256: hash, Size: 1, Release: "net", Version: "1.0.0"}

	manifest.RegistryFiles = map[string]RegistryFileSection{
		"ns-bbbbbbbbbbbbbbbbbbbb": {Version: RegistryFileSectionVersion, Files: []RegistryFileEntry{entry}},
	}
	if err := checkDamagedRegistryFiles(manifest); err == nil {
		t.Fatal("a release of another namespace names the damaged file, want a refusal")
	}

	whole := RegistryFileEntry{SHA256: strings.Repeat("b", 64), Size: 1, Release: "net", Version: "1.0.0"}
	invalid := RegistryFileEntry{SHA256: "../x", Size: 1, Release: "net", Version: "1.0.0"}

	manifest.RegistryFiles = map[string]RegistryFileSection{
		ns: {Version: RegistryFileSectionVersion, Files: []RegistryFileEntry{entry, whole, invalid}},
	}
	if err := checkDamagedRegistryFiles(manifest); err != nil {
		t.Fatalf("a damaged file with its release = %v, want nil", err)
	}

	// Only the damaged file leaves the section. A hash that is not valid stays,
	// so that the read of the files refuses it.
	if held := heldRegistryFiles(manifest, ns).Files; !slices.Equal(held, []RegistryFileEntry{whole, invalid}) {
		t.Fatalf("held files = %+v, want the whole and the invalid entry", held)
	}
}

// TestRecordNotHeldNamesTheFiles proves that a restore of a backup that holds no
// copy of a registry file writes one audit event with the key and the release,
// and that a restore of a full backup writes none.
func TestRecordNotHeldNamesTheFiles(t *testing.T) {
	t.Parallel()

	key := "namespaces/ns-aaaaaaaaaaaaaaaaaaaa/registry/sha256/" + strings.Repeat("a", 64)
	manifest := testManifest(t, nil, []DamagedBlob{entryOf(key, DamageMissing)})
	named := findingsOf(manifest)
	file := liveFileOf(manifest.Damaged[0])
	file.Text = `file of registry release "net"`
	named.Files = []LiveFile{file}

	u := newLiveBlobSetup(true)
	fence := stepContextWith(t, nil).Fence

	if err := u.svc.recordNotHeld(t.Context(), fence, keyInput(), manifest, &named); err != nil {
		t.Fatalf("recordNotHeld = %v", err)
	}

	if len(u.live.events) != 1 {
		t.Fatalf("audit events = %v, want one", u.live.events)
	}

	event := u.live.events[0]
	for _, want := range []string{"leaves out 1 blobs", key, file.Text} {
		if !strings.Contains(event, want) {
			t.Errorf("audit event = %q, want it to hold %q", event, want)
		}
	}

	full := testManifest(t, nil, nil)

	u = newLiveBlobSetup(true)
	if err := u.svc.recordNotHeld(t.Context(), stepContextWith(t, nil).Fence, keyInput(), full, nil); err != nil {
		t.Fatalf("recordNotHeld of a full backup = %v", err)
	}

	if len(u.live.events) != 0 {
		t.Fatalf("audit events of a full backup = %v, want none", u.live.events)
	}
}

// TestFindingsAuditObjectFitsAnEvent proves that many files with long names give
// an audit text that a store accepts, with the count of the files that it
// leaves out. A text that is too long would stop the restore.
func TestFindingsAuditObjectFitsAnEvent(t *testing.T) {
	t.Parallel()

	found := BlobFindings{Named: 2000, Missing: 1200, Damaged: 0, DamagedHeld: 0, Keys: nil, Files: nil}
	for i := range MaxReportedLiveFiles {
		file := liveFileOf(entryOf(fmt.Sprintf("namespaces/ns-a/registry/sha256/%0300d", i), DamageMissing))
		file.Release, file.Version = strings.Repeat("\"", 500), strings.Repeat("\\", 500)
		file.Text = file.describe()
		found.Files = append(found.Files, file)
	}

	for _, object := range []string{
		notHeldAuditObject(keyInput(), found), preBackupFindingsAuditObject(keyInput(), "bkp-pre", found),
	} {
		if err := ValidateRestoreEvent(object); err != nil {
			t.Fatalf("event of %d bytes = %v, want nil", len(object), err)
		}

		if !strings.Contains(object, found.Files[0].Text) || !strings.HasSuffix(object, " more") {
			t.Fatalf("event = %q, want the first file and the count of the others", object)
		}
	}
}

// TestRegistryFilesAreNamedFromTheRows proves that the release of a damaged
// registry file comes from the release rows of the backup, that a different
// manifest only sets a mark, and that rows that do not decode are corrupt.
func TestRegistryFilesAreNamedFromTheRows(t *testing.T) {
	t.Parallel()

	hash := strings.Repeat("a", 64)
	row := func(name, stored string) map[string]any {
		return map[string]any{"kind": "module", "name": name, "version": "1.0.0", "stored_files_json": stored}
	}
	stored := `[{"sha256":"` + hash + `","size":1,"md5":""}]`

	many := make([]map[string]any, 0, MaxReleasesOfFile+2)
	for range MaxReleasesOfFile + 2 {
		many = append(many, row("net", stored))
	}

	named := `file of registry release "net" version "1.0.0" in namespace "acme"`
	differs := ", and the manifest of the backup names another release"

	for _, tc := range []struct {
		name, listed, want string
		rows               []map[string]any
	}{
		{name: "the manifest agrees", listed: "net", rows: []map[string]any{row("net", stored)}, want: named},
		{name: "a wrong name", listed: "harmless", rows: []map[string]any{row("net", stored)}, want: named + differs},
		{name: "a control character", listed: "a\nb", rows: []map[string]any{row("net", stored)}, want: named + differs},
		{
			name: "two releases share the file", listed: "vpc",
			rows: []map[string]any{row("net", stored), row("vpc", stored)}, want: `file of registry release "net" version "1.0.0", "vpc" version "1.0.0" in namespace "acme"`,
		},
		{
			name: "no row names the file", listed: "harmless", rows: []map[string]any{row("net", "")},
			want: `registry file that no release of the backup names in namespace "acme"`,
		},
		{
			name: "more releases than the limit", listed: "net", rows: many,
			want: "file of registry release " + strings.Repeat(`"net" version "1.0.0", `, MaxReleasesOfFile-1) +
				`"net" version "1.0.0" and 2 more in namespace "acme"`,
		},
		{name: "a row that does not decode", listed: "net", rows: []map[string]any{row("net", "{")}, want: ""},
		{name: "a hash that is not valid", listed: "net", rows: []map[string]any{row("net", `[{"sha256":"../x"}]`)}, want: ""},
	} {
		f := newJobsFixture(t, nil)
		for _, r := range tc.rows {
			r["namespace_id"] = f.nsID
		}

		f.writeFixtureTable(t, "registry_releases", tc.rows)
		f.manifest.Damaged = []DamagedBlob{entryOf("namespaces/"+f.nsID+"/registry/sha256/"+hash, DamageMissing)}
		f.manifest.RegistryFiles = map[string]RegistryFileSection{f.nsID: {
			Version: RegistryFileSectionVersion,
			Files:   []RegistryFileEntry{{SHA256: hash, Size: 1, Release: tc.listed, Version: "1.0.0"}},
		}}

		files, err := liveFilesOf(t.Context(), f.open, f.manifest)

		switch {
		case tc.want == "" && !errors.Is(err, ErrCorrupt):
			t.Errorf("%s: liveFilesOf = %v, want ErrCorrupt", tc.name, err)
		case tc.want == "":
		case err != nil || len(files) != 1:
			t.Errorf("%s: liveFilesOf = %+v, %v, want one file", tc.name, files, err)
		case files[0].Text != tc.want:
			t.Errorf("%s: text = %q, want %q", tc.name, files[0].Text, tc.want)
		default:
		}
	}
}

// TestLiveBlobsErrorNamesLostStateFirst proves that a stop at wrong bytes also
// names a missing state, before the reason of the stop, and that the count of
// the other states is a lower bound when the list of files is not complete.
func TestLiveBlobsErrorNamesLostStateFirst(t *testing.T) {
	t.Parallel()

	state := func(name string, s DamageState) LiveFile {
		file := liveFileOf(entryOf("namespaces/ns-a/tofu/"+name+"/sv-1/a1", s))
		file.Text = file.describe()

		return file
	}
	found := BlobFindings{Named: 900, Missing: 1, Damaged: 1, DamagedHeld: 0, Keys: []string{"k"}, Files: []LiveFile{
		state("ws-lost", DamageMissing), state("ws-bad", DamageMismatch),
	}}

	err := checkFindings(found, EffectiveMissingBlobLimit(), []string{"k"}, nil)
	if err == nil || !errors.Is(err, ErrLiveBlobsDamaged) {
		t.Fatalf("checkFindings = %v, want ErrLiveBlobsDamaged", err)
	}

	want := "lost state: " + found.Files[0].Text + " (missing); " + found.Files[1].Text + " (damaged). The backup before"
	if !strings.HasPrefix(err.Error(), want) || !strings.Contains(err.Error(), "also found 1 live blobs missing") {
		t.Fatalf("error = %q, want it to start with %q and to count the missing blob", err, want)
	}

	for range 5 {
		found.Files = append(found.Files, state("ws-more", DamageMismatch))
	}

	found.Damaged = 500
	if got := lostStateTexts(found, maxStateTexts); !strings.HasSuffix(got, "; and at least 4 more") {
		t.Fatalf("lost state = %q, want a lower bound of 4 more", got)
	}
}

// TestReleaseRowKeys proves that a release row gives each key once, in the
// order of the row, and that a row with more files than a release can have is
// corrupt.
func TestReleaseRowKeys(t *testing.T) {
	t.Parallel()

	const ns = "ns-aaaaaaaaaaaaaaaaaaaa"

	row := func(hashes ...string) namedRow {
		docs := make([]map[string]string, 0, len(hashes))
		for _, hash := range hashes {
			docs = append(docs, map[string]string{"sha256": hash})
		}

		stored, err := json.Marshal(docs)
		if err != nil {
			t.Fatalf("encode the files: %v", err)
		}

		return namedRow{
			values: []any{ns, string(stored)}, pos: map[string]int{portColNamespaceID: 0, "stored_files_json": 1},
		}
	}
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	prefix := "namespaces/" + ns + "/registry/sha256/"

	keys, err := registryRowKeys(row(b, a, b, a))
	if err != nil || !slices.Equal(keys, []string{prefix + b, prefix + a}) {
		t.Fatalf("keys = %v, %v, want each key once in the order of the row", keys, err)
	}

	full := slices.Repeat([]string{a}, maxFilesOfReleaseRow)
	if _, err := registryRowKeys(row(full...)); err != nil {
		t.Fatalf("keys of a full release = %v, want nil", err)
	}

	if _, err := registryRowKeys(row(append(full, a)...)); err == nil || !errors.Is(err, ErrCorrupt) {
		t.Fatalf("keys of a row with too many files = %v, want ErrCorrupt", err)
	}
}

// TestShortTextNamesTheFirstReleases proves that a text that is too long for an
// audit event names the first releases and counts the others, and that the
// event holds it.
func TestShortTextNamesTheFirstReleases(t *testing.T) {
	t.Parallel()

	file := liveFileOf(entryOf("namespaces/ns-a/registry/sha256/aa", DamageMissing))
	for i := range MaxReleasesOfFile {
		addRelease(&file, FileRelease{Name: fmt.Sprintf("r%d-%s", i, strings.Repeat("n", 100)), Version: "1.0.0"})
	}

	file.OtherReleases = 5
	file.Text = file.describe()

	short := file.shortText(maxFileTextBytes)
	if len(file.Text) <= maxFileTextBytes || short == "" || len(short) > maxFileTextBytes {
		t.Fatalf("short text = %d of %d bytes, want at most %d", len(short), len(file.Text), maxFileTextBytes)
	}

	named := strings.Count(short, "-nnn")
	if named == 0 || !strings.Contains(short, fmt.Sprintf(" and %d more", MaxReleasesOfFile+5-named)) {
		t.Fatalf("short text = %q, want the first releases and the count of the others", short)
	}

	found := BlobFindings{
		Named: 1, Missing: 1, Damaged: 0, DamagedHeld: 0, Keys: nil, Files: []LiveFile{file},
	}
	if object := notHeldAuditObject(keyInput(), found); !strings.Contains(object, short) {
		t.Fatalf("event = %q, want the short text", object)
	}

	if len(file.Releases) != MaxReleasesOfFile || file.shortText(1) != "" {
		t.Fatalf("releases = %d, want the file unchanged and no text in 1 byte", len(file.Releases))
	}
}

// TestMarkCopies proves that each file says whether the restored backup lists
// its key, and that the count holds the damaged files only and not a missing
// one.
func TestMarkCopies(t *testing.T) {
	t.Parallel()

	const missing, damaged, newer = "namespaces/ns-a/tofu/ws/sv-1/a", "namespaces/ns-a/tofu/ws/sv-2/a",
		"namespaces/ns-a/tofu/ws/sv-3/a"

	manifest := testManifest(t, nil, []DamagedBlob{
		entryOf(missing, DamageMissing), entryOf(damaged, DamageMismatch), entryOf(newer, DamageMismatch),
	})
	restored := testManifest(t, []ManifestBlob{
		{Key: missing, Size: 1, MD5: "", Sealed: false}, {Key: damaged, Size: 1, MD5: "", Sealed: false},
	}, nil)

	found := findingsOf(manifest)
	found.Files = orderedLiveFiles(manifest.Damaged)
	markCopies(&found, manifest, restored)

	if found.DamagedHeld != 1 {
		t.Fatalf("damaged files with a copy = %d, want 1: the missing file does not count", found.DamagedHeld)
	}

	want := map[string]CopyState{missing: CopyHeld, damaged: CopyHeld, newer: CopyNotHeld}
	for i := range found.Files {
		if file := &found.Files[i]; file.RestoredBackup != want[file.Key] {
			t.Fatalf("%s = %q, want %q", file.Key, file.RestoredBackup, want[file.Key])
		}
	}
}

// TestMarkRestoredCopiesRefusesAChangedManifest changes the manifest of the
// restored backup in the target after the stage pinned it. The step then stops
// the restore with one audit event, and it takes no fact from the changed
// manifest. An unchanged manifest writes no event.
func TestMarkRestoredCopiesRefusesAChangedManifest(t *testing.T) {
	t.Parallel()

	const key = "namespaces/ns-a/tofu/ws/sv-1/a"

	u := newLiveBlobSetup(true)
	in := keyInput()
	in.BackupID = preBackupID

	restored := testManifest(t, nil, nil)
	putManifest(t, u.target, restored)

	pinned, err := u.svc.pinManifest(t.Context(), in.BackupID)
	if err != nil {
		t.Fatalf("pin the manifest: %v", err)
	}

	area, err := NewStagingArea(in.ID, 1)
	if err != nil {
		t.Fatalf("staging area: %v", err)
	}

	var dev devRun

	raw, err := encodeStageResult(in, area, pinned, nil, &dev)
	if err != nil {
		t.Fatalf("encode the stage result: %v", err)
	}

	sc := stepContextWith(t, nil)
	sc.Operation.Steps = []durable.StepRecord{{Name: RestoreStepStage, Result: raw, DoneAt: time.Time{}}}
	manifest := testManifest(t, nil, []DamagedBlob{entryOf(key, DamageMismatch)})
	found := findingsOf(manifest)

	err = u.svc.markRestoredCopies(t.Context(), sc, in, manifest, &found)
	if err != nil || found.DamagedHeld != 0 {
		t.Fatalf("markRestoredCopies = %v with %d copies, want nil and 0", err, found.DamagedHeld)
	}

	if len(u.live.events) != 0 {
		t.Fatalf("events of an unchanged manifest = %q, want none", u.live.events)
	}

	restored.Blobs = []ManifestBlob{{Key: key, Size: 1, MD5: strings.Repeat("0", 32), Sealed: false}}
	putManifest(t, u.target, restored)

	err = u.svc.markRestoredCopies(t.Context(), sc, in, manifest, &found)
	if err == nil || !errors.Is(err, ErrCorrupt) || found.DamagedHeld != 0 {
		t.Fatalf("a changed manifest = %v with %d copies, want ErrCorrupt and 0", err, found.DamagedHeld)
	}

	if want := changedManifestAuditObject(in); len(u.live.events) != 1 || u.live.events[0] != want {
		t.Fatalf("events = %q, want one %q", u.live.events, want)
	}
}
