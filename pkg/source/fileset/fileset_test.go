package fileset_test

import (
	"archive/tar"
	"bytes"
	"encoding/hex"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"testing"

	"opendustpan.org/opendustpan/pkg/source/fileset"
)

//nolint:gochecknoglobals // A flag of the test binary.
var update = flag.Bool("update", false, "write the golden files")

// TestGolden pins each byte of the format. A change of a golden file changes
// the digest of every file set, so it needs a new version of the manifest.
func TestGolden(t *testing.T) {
	t.Parallel()

	set, raw := mustConvert(t, sample()...)
	for name, got := range map[string]string{
		"manifest.json": string(set.Manifest()),
		"digest.txt":    set.Digest(),
		"tar.hex":       hex.Dump(raw),
	} {
		path := filepath.Join("testdata", name)

		if *update {
			if err := os.WriteFile(path, []byte(got+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}

		want, err := os.ReadFile(path) //nolint:gosec // The path is one of three constants.
		if err != nil {
			t.Fatal(err)
		}

		if got+"\n" != string(want) {
			t.Errorf("%s differs from the golden file:\n%s", name, got)
		}
	}
}

// TestTarReader reads the tar file with the standard library, which shares no
// code with the encoder.
func TestTarReader(t *testing.T) {
	t.Parallel()

	set, raw := mustConvert(t, sample()...)
	if set.TarSize() != int64(len(raw)) {
		t.Errorf("TarSize = %d, the file has %d bytes", set.TarSize(), len(raw))
	}

	r := tar.NewReader(bytes.NewReader(raw))
	got := map[string]string{}

	for {
		hdr, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			t.Fatalf("Next: %v", err)
		}

		body, err := io.ReadAll(r)
		if err != nil {
			t.Fatalf("read %q: %v", hdr.Name, err)
		}

		got[hdr.Name] = string(body) + hdr.Linkname
	}

	for _, m := range sample() {
		if m.hdr.Typeflag == tar.TypeDir {
			continue
		}

		text, ok := got[m.hdr.Name]
		if !ok || text != m.body+m.hdr.Linkname {
			t.Errorf("entry %q = %q, %v, want %q", m.hdr.Name, text, ok, m.body+m.hdr.Linkname)
		}
	}
}

func TestSameBytes(t *testing.T) {
	t.Parallel()

	first, firstTar := mustConvert(t, sample()...)
	second, secondTar := mustConvert(t, shuffled(sample())...)

	if first.Digest() != second.Digest() || !bytes.Equal(firstTar, secondTar) {
		t.Errorf("one tree gives the digests %s and %s", first.Digest(), second.Digest())
	}

	third, _ := mustConvert(t, append(sample(), file("new.tf", ""))...)
	if third.Digest() == first.Digest() {
		t.Error("two trees give one digest")
	}
}

func TestRoundTrip(t *testing.T) {
	t.Parallel()

	made, raw := mustConvert(t, sample()...)

	set, err := fileset.Read(made.Manifest(), made.Digest(), fileset.DefaultLimits())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	root := openRoot(t)
	if err = set.Unpack(bytes.NewReader(raw), root); err != nil {
		t.Fatalf("Unpack: %v", err)
	}

	mustNotExist(t, filepath.Join(root.Name(), "empty"))

	for _, m := range sample() {
		if m.hdr.Typeflag == tar.TypeReg {
			checkFile(t, root, m)
		}
	}

	if body, err := root.ReadFile("modules/shared.tf"); err != nil || string(body) != "resource {}\n" {
		t.Errorf("the file behind the link = %q, %v", body, err)
	}
}

func checkFile(t *testing.T, root *os.Root, m member) {
	t.Helper()

	info, err := root.Lstat(m.hdr.Name)
	if err != nil {
		t.Errorf("Lstat(%q): %v", m.hdr.Name, err)

		return
	}

	if got := int64(info.Mode()); got != m.hdr.Mode {
		t.Errorf("mode of %q = %o, want %o", m.hdr.Name, got, m.hdr.Mode)
	}

	if body, err := root.ReadFile(m.hdr.Name); err != nil || string(body) != m.body {
		t.Errorf("ReadFile(%q) = %q, %v, want %q", m.hdr.Name, body, err, m.body)
	}
}

func TestEmpty(t *testing.T) {
	t.Parallel()

	made, raw := mustConvert(t)

	set, err := fileset.Read(made.Manifest(), made.Digest(), fileset.DefaultLimits())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	if err = set.Unpack(bytes.NewReader(raw), openRoot(t)); err != nil {
		t.Fatalf("Unpack: %v", err)
	}
}

var errBroken = errors.New("broken device")

type broken struct{}

func (broken) Read([]byte) (int, error)          { return 0, errBroken }
func (broken) Write([]byte) (int, error)         { return 0, errBroken }
func (broken) ReadAt([]byte, int64) (int, error) { return 0, errBroken }

// TestOwnCause checks that a failed device is never reported as bad data.
func TestOwnCause(t *testing.T) {
	t.Parallel()

	archive := archiveOf(t, sample()...)
	made, raw := mustConvert(t, sample()...)
	limits := fileset.DefaultLimits()

	cases := map[string]func() error{
		"archive": func() error {
			r := io.MultiReader(bytes.NewReader(archive[:40]), broken{})
			_, err := fileset.Convert(r, spool(t), io.Discard, producer(), limits)

			return err
		},
		"after the archive": func() error {
			r := io.MultiReader(bytes.NewReader(archive), broken{})
			_, err := fileset.Convert(r, spool(t), io.Discard, producer(), limits)

			return err
		},
		"spool": func() error {
			_, err := fileset.Convert(bytes.NewReader(archive), broken{}, io.Discard, producer(), limits)

			return err
		},
		"output": func() error {
			_, err := fileset.Convert(bytes.NewReader(archive), spool(t), broken{}, producer(), limits)

			return err
		},
		"tar file": func() error {
			return made.Unpack(io.MultiReader(bytes.NewReader(raw[:600]), broken{}), openRoot(t))
		},
	}

	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := call()
			if !errors.Is(err, errBroken) || errors.Is(err, fileset.ErrArchive) ||
				errors.Is(err, fileset.ErrCorrupt) || errors.Is(err, fileset.ErrLimit) {
				t.Errorf("error = %v, want only the cause", err)
			}
		})
	}
}
