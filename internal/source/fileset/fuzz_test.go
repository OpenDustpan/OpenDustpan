package fileset_test

import (
	"bytes"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/source/fileset"
)

func fuzzLimits() fileset.Limits {
	return fileset.Limits{Manifest: 1 << 16, Content: 1 << 16, File: 1 << 15, Entries: 50}
}

// FuzzConvert reads any bytes as the tar file of an archive. No input makes a
// panic or an error that is not of the package, and Read and Unpack accept each
// file set that Convert makes.
func FuzzConvert(f *testing.F) {
	f.Add(tarOf(f, sample()...))
	f.Add(tarOf(f, file("a", "x"), link("b/l", "../a")))
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, raw []byte) {
		made, out, err := convert(t, gzipped(t, raw), fuzzLimits())
		if err != nil {
			if !errors.Is(err, fileset.ErrArchive) && !errors.Is(err, fileset.ErrLimit) {
				t.Fatalf("Convert = %v, want an error of the package", err)
			}

			return
		}

		set, err := fileset.Read(made.Manifest(), made.Digest(), fuzzLimits())
		if err != nil {
			t.Fatalf("Read of a converted file set: %v", err)
		}

		if err = set.Unpack(bytes.NewReader(out), openRoot(t)); err != nil {
			t.Fatalf("Unpack of a converted file set: %v", err)
		}
	})
}

// FuzzRead reads any bytes as a manifest with a correct digest. An accepted
// manifest is the canonical one.
func FuzzRead(f *testing.F) {
	made, _ := mustConvert(f, sample()...)
	f.Add(made.Manifest())
	f.Add([]byte(`{}`))

	f.Fuzz(func(t *testing.T, raw []byte) {
		set, err := fileset.Read(raw, digest(raw), fuzzLimits())
		if err != nil {
			if !errors.Is(err, fileset.ErrCorrupt) && !errors.Is(err, fileset.ErrLimit) {
				t.Fatalf("Read = %v, want an error of the package", err)
			}

			return
		}

		if !bytes.Equal(set.Manifest(), raw) {
			t.Fatal("Read accepts a manifest that it does not write")
		}

		if err = set.Unpack(bytes.NewReader(nil), openRoot(t)); !errors.Is(err, fileset.ErrCorrupt) {
			t.Fatalf("Unpack of nothing = %v, want ErrCorrupt", err)
		}
	})
}
