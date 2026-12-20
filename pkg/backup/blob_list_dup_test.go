package backup_test

import (
	"encoding/json"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
)

// dupKey is the blob key that the export names twice in the cases below.
const dupKey = "namespaces/ns-aaaaaaaaaaaaaaaaaaaa/tofu/ws1/sv1/a1"

// TestRunNamesARepeatedBlobKeyOnce proves that a backup whose export names one
// key twice with the same bytes copies the blob and names it once in the
// manifest. The store collector keeps no set of the keys, so the backup drops
// the repeat after its sort.
func TestRunNamesARepeatedBlobKeyOnce(t *testing.T) {
	t.Parallel()

	data := []byte(`{"state":1}`)
	ref := blobRef(dupKey, data)
	fix := newFixture(t, &stubExporter{sum: testSummary(ref, ref), data: []byte("sqlite-image-bytes"), err: nil}, 0)
	seedSource(t, fix.source, map[string][]byte{dupKey: data})

	mustRun(t, fix.service, "bkp-dup")

	var manifest backup.Manifest
	if err := json.Unmarshal(fix.target.readObject(t, manifestKeyOf("bkp-dup")), &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}

	if len(manifest.Blobs) != 1 || manifest.Blobs[0].Key != dupKey {
		t.Fatalf("manifest blobs = %+v, want %s once", manifest.Blobs, dupKey)
	}

	if err := backup.Check(t.Context(), fix.target, "bkp-dup"); err != nil {
		t.Fatalf("check backup: %v", err)
	}
}

// TestRunRefusesABlobKeyWithTwoContents proves that a backup whose export
// names one key twice with another size, MD5 or seal flag fails before the
// first copy and writes no manifest: the backup cannot know which bytes are
// correct, and a restore refuses such a manifest.
func TestRunRefusesABlobKeyWithTwoContents(t *testing.T) {
	t.Parallel()

	data := []byte(`{"state":1}`)
	ref := blobRef(dupKey, data)

	otherSize := ref
	otherSize.Size++

	otherMD5 := ref
	otherMD5.MD5[0]++

	sealed := ref
	sealed.Sealed = true

	for name, other := range map[string]backup.BlobRef{
		"another size": otherSize, "another MD5": otherMD5, "another seal flag": sealed,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fix := newFixture(
				t, &stubExporter{sum: testSummary(ref, other), data: []byte("sqlite-image-bytes"), err: nil}, 0,
			)
			seedSource(t, fix.source, map[string][]byte{dupKey: data})

			_, err := fix.service.Run(t.Context(), "bkp-conflict")
			assertRunFailed(t, err, backup.ErrConflictingBlob)
			assertFailed(t, fix.registry, "bkp-conflict")
			assertNoManifest(t, fix.target, "bkp-conflict")

			if fix.target.has("blobs/" + dupKey) {
				t.Fatal("target holds a copy of a blob whose key the export names with two contents, want none")
			}
		})
	}
}
