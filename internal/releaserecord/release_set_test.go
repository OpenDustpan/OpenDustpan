package releaserecord_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const verifyVersion = "v1.2.3"

// archiveEntry is one entry of a test archive.
type archiveEntry struct {
	name     string
	body     string
	mode     int64
	typeflag byte
	link     string
}

func fileEntry(name, body string, mode int64) archiveEntry {
	return archiveEntry{name: name, body: body, mode: mode, typeflag: tar.TypeReg, link: ""}
}

func dirEntry(name string) archiveEntry {
	return archiveEntry{name: name, body: "", mode: 0o755, typeflag: tar.TypeDir, link: ""}
}

// goodEntries returns the entries of a good archive. The binary is a script
// that writes the file "ran" when it runs, so that a verify that runs the
// binary leaves a trace. It holds the stamp as text.
func goodEntries(stamp string) []archiveEntry {
	binary := "#!/bin/sh\ntouch ran\n# main.version=" + stamp + "\"\n"

	return []archiveEntry{
		fileEntry("opendustpan", binary, 0o755),
		fileEntry("LICENSE", "license", 0o644),
		fileEntry("README.md", "readme", 0o644),
		dirEntry("third_party_licenses"),
		fileEntry("third_party_licenses/example.com/mod/LICENSE", "mit", 0o644),
	}
}

// plus returns the good entries and the extra entry.
func plus(extra archiveEntry) []archiveEntry {
	return append(goodEntries(verifyVersion), extra)
}

func packArchive(t *testing.T, entries []archiveEntry) []byte {
	t.Helper()

	var buf bytes.Buffer

	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)

	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Mode: e.mode, Typeflag: e.typeflag, Linkname: e.link}
		if e.typeflag == tar.TypeReg {
			hdr.Size = int64(len(e.body))
		}

		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}

		if e.typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	return buf.Bytes()
}

// writeSet writes four archives and a SHA256SUMS file in a new directory. The
// linux/amd64 archive holds the entries that the case gives, or the good
// entries when it gives none.
func writeSet(t *testing.T, entries []archiveEntry) string {
	t.Helper()

	dir := t.TempDir()

	var sums strings.Builder

	for _, platform := range archivePlatforms() {
		name := "opendustpan_" + verifyVersion + "_" + platform + ".tar.gz"

		list := goodEntries(verifyVersion)
		if platform == "linux_amd64" && entries != nil {
			list = entries
		}

		data := packArchive(t, list)
		sum := sha256.Sum256(data)

		writeIn(t, dir, name, data)

		sums.WriteString(hex.EncodeToString(sum[:]) + "  " + name + "\n")
	}

	writeIn(t, dir, "SHA256SUMS", []byte(sums.String()))

	return dir
}

func removeFile(name string) func(t *testing.T, dir string) {
	return func(t *testing.T, dir string) {
		t.Helper()

		root := openRootOf(t, dir)
		defer closeRoot(t, root)

		if err := root.Remove(name); err != nil {
			t.Fatal(err)
		}
	}
}

func addFile(name string) func(t *testing.T, dir string) {
	return func(t *testing.T, dir string) {
		t.Helper()

		writeIn(t, dir, name, []byte("x"))
	}
}

// editSums changes the lines of SHA256SUMS.
func editSums(change func(lines []string) []string) func(t *testing.T, dir string) {
	return func(t *testing.T, dir string) {
		t.Helper()

		lines := strings.Split(strings.TrimSuffix(string(readIn(t, dir, "SHA256SUMS")), "\n"), "\n")

		writeIn(t, dir, "SHA256SUMS", []byte(strings.Join(change(lines), "\n")+"\n"))
	}
}

// replaceWithLink moves a file out of the set and puts a symbolic link of the
// same name in its place. The link points to the moved file, so the bytes are
// right and only a check for links can refuse the set.
func replaceWithLink(name string) func(t *testing.T, dir string) {
	return func(t *testing.T, dir string) {
		t.Helper()

		target := filepath.Join(t.TempDir(), name)
		if err := os.Rename(filepath.Join(dir, name), target); err != nil {
			t.Fatal(err)
		}

		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func openRootOf(t *testing.T, dir string) *os.Root {
	t.Helper()

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}

	return root
}

func writeIn(t *testing.T, dir, name string, data []byte) {
	t.Helper()

	root := openRootOf(t, dir)
	defer closeRoot(t, root)

	if err := root.WriteFile(name, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readIn(t *testing.T, dir, name string) []byte {
	t.Helper()

	root := openRootOf(t, dir)
	defer closeRoot(t, root)

	data, err := root.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}

	return data
}
