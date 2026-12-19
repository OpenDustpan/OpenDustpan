package backup

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

// TestOrderBlobsHostileLists sends hostile blob lists straight to orderBlobs,
// as if the store collector and the export did not drop or refuse a repeated
// key.
func TestOrderBlobsHostileLists(t *testing.T) {
	t.Parallel()

	a := BlobRef{MD5: [16]byte{1}, Key: "k/a", Size: 3, Sealed: false}
	b := BlobRef{MD5: [16]byte{2}, Key: "k/b", Size: 4, Sealed: true}

	otherSize, otherMD5, otherSeal := a, a, a
	otherSize.Size = 9
	otherMD5.MD5[1] = 7
	otherSeal.Sealed = true

	for _, tc := range []struct {
		name string
		in   []BlobRef
		want []BlobRef
		err  error
	}{
		{name: "out of order", in: []BlobRef{b, a}, want: []BlobRef{a, b}, err: nil},
		{name: "the same reference twice", in: []BlobRef{a, b, a}, want: []BlobRef{a, b}, err: nil},
		{name: "the same reference three times", in: []BlobRef{a, a, a}, want: []BlobRef{a}, err: nil},
		{name: "one key with another size", in: []BlobRef{a, b, otherSize}, want: nil, err: ErrConflictingBlob},
		{name: "one key with another MD5", in: []BlobRef{otherMD5, a}, want: nil, err: ErrConflictingBlob},
		{name: "one key with another seal flag", in: []BlobRef{a, otherSeal}, want: nil, err: ErrConflictingBlob},
		{name: "empty", in: nil, want: []BlobRef{}, err: nil},
	} {
		got, err := orderBlobs(slices.Clone(tc.in))
		if tc.err != nil {
			if !errors.Is(err, tc.err) || got != nil {
				t.Errorf("%s: orderBlobs = %v, %v, want %v", tc.name, got, err, tc.err)
			}

			continue
		}

		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: orderBlobs = %v, %v, want %v", tc.name, got, err, tc.want)
		}
	}
}

// TestRecordCopyRefusesAnEntryThatIsNotValid sends hostile copy entries
// straight to recordCopy: an entry of another key or with an MD5 that is not
// one MD5 in hexadecimal never changes the reference.
func TestRecordCopyRefusesAnEntryThatIsNotValid(t *testing.T) {
	t.Parallel()

	ref := BlobRef{MD5: [16]byte{1}, Key: "k/a", Size: 3, Sealed: true}
	sealedMD5 := hex.EncodeToString([]byte("0123456789abcdef"))

	for name, entry := range map[string]ManifestBlob{
		"another key":            {Key: "k/b", Size: 5, MD5: sealedMD5, Sealed: true},
		"an MD5 that is not hex": {Key: "k/a", Size: 5, MD5: "zz", Sealed: true},
		"a short MD5":            {Key: "k/a", Size: 5, MD5: "0123", Sealed: true},
		"a long MD5":             {Key: "k/a", Size: 5, MD5: sealedMD5 + "00", Sealed: true},
	} {
		got := ref
		if err := recordCopy(&got, entry); !errors.Is(err, ErrCorrupt) || got != ref {
			t.Errorf("%s: recordCopy = %v, reference %+v, want ErrCorrupt and %+v", name, err, got, ref)
		}
	}

	got := ref
	if err := recordCopy(&got, ManifestBlob{Key: "k/a", Size: 5, MD5: sealedMD5, Sealed: true}); err != nil {
		t.Fatalf("recordCopy of a valid entry = %v", err)
	}

	want := BlobRef{MD5: [16]byte{}, Key: "k/a", Size: 5, Sealed: true}
	copy(want.MD5[:], "0123456789abcdef")

	if got != want {
		t.Fatalf("reference after the copy = %+v, want %+v", got, want)
	}
}

// TestCopiedBlobsLeavesOutTheSkippedIndexes proves that the blob list of the
// manifest leaves out each damaged blob by its index, also when another
// reference has the same key, and stops when the reader stops.
func TestCopiedBlobsLeavesOutTheSkippedIndexes(t *testing.T) {
	t.Parallel()

	refs := []BlobRef{
		{MD5: [16]byte{1}, Key: "k/a", Size: 1, Sealed: false},
		{MD5: [16]byte{2}, Key: "k/a", Size: 2, Sealed: false},
		{MD5: [16]byte{3}, Key: "k/c", Size: 3, Sealed: true},
		{MD5: [16]byte{4}, Key: "k/d", Size: 4, Sealed: false},
	}
	list := copiedBlobs{refs: refs, skipped: []int{0, 3}}

	got := slices.Collect(list.all())
	want := []ManifestBlob{
		{Key: "k/a", Size: 2, MD5: hex.EncodeToString(refs[1].MD5[:]), Sealed: false},
		{Key: "k/c", Size: 3, MD5: hex.EncodeToString(refs[2].MD5[:]), Sealed: true},
	}

	if !slices.Equal(got, want) {
		t.Fatalf("entries = %+v, want %+v", got, want)
	}

	for entry := range list.all() {
		if entry.Key != "k/a" {
			t.Fatalf("first entry = %+v, want k/a", entry)
		}

		break
	}
}

// TestWriteManifestJSONWithANilList proves that a nil blob list writes the
// manifest with an empty list, as json.Marshal does, and does not panic.
func TestWriteManifestJSONWithANilList(t *testing.T) {
	t.Parallel()

	manifest := streamManifest()
	manifest.Blobs = []ManifestBlob{}

	want, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("encode manifest: %v", err)
	}

	var got bytes.Buffer
	if err := writeManifestJSON(&got, manifest, nil); err != nil {
		t.Fatalf("writeManifestJSON = %v", err)
	}

	if !bytes.Equal(got.Bytes(), want) {
		t.Fatalf("manifest = %s, want %s", got.Bytes(), want)
	}
}
