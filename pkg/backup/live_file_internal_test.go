package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/blob"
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
		`state of workspace "net?\"x" in namespace "acme", version sv-1 (serial 7)`,
		`state of workspace "ws-gone" in namespace "acme", version sv-gone (serial 0)`,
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

// TestBackupCopyBlobsChecksTheContentKeyOfARegistryFile sends a registry file
// whose bytes match the size and the MD5 of its row and not the SHA-256 of its
// key, so that only the check of the content key finds it. A backup before a
// restore records it, any other backup stops, and neither leaves the bad copy
// in the target.
func TestBackupCopyBlobsChecksTheContentKeyOfARegistryFile(t *testing.T) {
	t.Parallel()

	other := sha256.Sum256([]byte("other bytes"))
	hash := hex.EncodeToString(other[:])
	key := "namespaces/ns-aaaaaaaaaaaaaaaaaaaa/registry/sha256/" + hash
	sections := map[string][]RegistryFileEntry{
		"ns-aaaaaaaaaaaaaaaaaaaa": {{SHA256: hash, Size: 1, Release: "net", Version: "1.0.0"}},
	}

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

		// The target held the key before: its copy stays.
		target.objects["blobs/"+key] = []byte("other bytes")

		if _, _, err = s.copyBlobs(t.Context(), []BlobRef{ref}, recordDamage, sections); err != nil {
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
	if err := u.svc.recordNotHeld(
		t.Context(),
		stepContextWith(t, nil).Fence,
		keyInput(),
		manifest,
		&named,
	); err != nil {
		t.Fatalf("recordNotHeld = %v", err)
	}

	if len(u.live.events) != 1 {
		t.Fatalf("audit events = %v, want one", u.live.events)
	}

	event := fmt.Sprint(u.live.events[0])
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

	found := BlobFindings{Named: 2000, Missing: 1200, Damaged: 0, Keys: nil, Files: nil}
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
