package release_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/release"
)

const testVersion = "v1.2.3"

// testArchive is the name of the archive that the verify cases change.
const testArchive = "opendustpan_" + testVersion + "_linux_amd64.tar.gz"

// stubBinary returns the bytes of a stub binary. It is a script that writes
// the file "ran" when it runs, so that a check that runs the binary leaves a
// trace. It holds the stamp as text, as the linker stores it.
func stubBinary(stamp string) string {
	return "#!/bin/sh\ntouch ran\n# main.version=" + stamp + "\"\n"
}

// entry is one entry of a test archive.
type entry struct {
	name     string
	body     string
	mode     int64
	typeflag byte
	link     string
}

func fileEntry(name, body string, mode int64) entry {
	return entry{name: name, body: body, mode: mode, typeflag: tar.TypeReg, link: ""}
}

func dirEntry(name string) entry {
	return entry{name: name, body: "", mode: 0o755, typeflag: tar.TypeDir, link: ""}
}

func linkEntry(name, target string, typeflag byte) entry {
	return entry{name: name, body: "", mode: 0o777, typeflag: typeflag, link: target}
}

// goodEntries returns the entries of a good archive.
func goodEntries(stamp string) []entry {
	return []entry{
		fileEntry("opendustpan", stubBinary(stamp), 0o755),
		fileEntry("LICENSE", "license", 0o644),
		fileEntry("README.md", "readme", 0o644),
		dirEntry("third_party_licenses"),
		fileEntry("third_party_licenses/example.com/mod/LICENSE", "mit", 0o644),
	}
}

func plus(extra ...entry) []entry {
	return append(goodEntries(testVersion), extra...)
}

func without(entries []entry, name string) []entry {
	out := make([]entry, 0, len(entries))

	for _, e := range entries {
		if e.name != name {
			out = append(out, e)
		}
	}

	return out
}

// packTar returns the tar bytes of the entries.
func packTar(t *testing.T, entries []entry) []byte {
	t.Helper()

	var buf bytes.Buffer

	tw := tar.NewWriter(&buf)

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

	return buf.Bytes()
}

// gzipBytes returns data in a gzip stream.
func gzipBytes(t *testing.T, data []byte) []byte {
	t.Helper()

	var buf bytes.Buffer

	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		t.Fatal(err)
	}

	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	return buf.Bytes()
}

func packArchive(t *testing.T, entries []entry) []byte {
	t.Helper()

	return gzipBytes(t, packTar(t, entries))
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)

	return hex.EncodeToString(sum[:])
}

// writeSet writes four archives and SHA256SUMS in a new directory. The
// linux/amd64 archive holds data when data is not nil, else the good entries.
func writeSet(t *testing.T, data []byte) string {
	t.Helper()

	dir := t.TempDir()

	var sums strings.Builder

	for _, name := range release.ArchiveNames(testVersion) {
		raw := packArchive(t, goodEntries(testVersion))
		if name == testArchive && data != nil {
			raw = data
		}

		writeIn(t, dir, name, raw)
		sums.WriteString(sha256Hex(raw) + "  " + name + "\n")
	}

	writeIn(t, dir, release.SumsName, []byte(sums.String()))

	return dir
}

func openRootOf(t *testing.T, dir string) *os.Root {
	t.Helper()

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})

	return root
}

func writeIn(t *testing.T, dir, name string, data []byte) {
	t.Helper()

	if err := openRootOf(t, dir).WriteFile(name, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readIn(t *testing.T, dir, name string) []byte {
	t.Helper()

	data, err := openRootOf(t, dir).ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}

	return data
}

// stubTools is a toolchain that writes stub files and records each call.
type stubTools struct {
	mu        sync.Mutex
	calls     []string
	recordErr error
	licenses  func(t *testing.T, dir string)
	t         *testing.T
}

func newStubTools(t *testing.T) *stubTools {
	t.Helper()

	return &stubTools{mu: sync.Mutex{}, calls: nil, recordErr: nil, licenses: nil, t: t}
}

func (s *stubTools) Calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]string(nil), s.calls...)
}

func (s *stubTools) CheckRecord(_ context.Context, version string) error {
	s.record("record " + version)

	return s.recordErr
}

func (s *stubTools) Compile(_ context.Context, p release.Platform, version, out string) error {
	s.record("compile " + p.OS + "/" + p.Arch)

	if err := os.WriteFile(out, []byte(stubBinary(version)+p.OS+"/"+p.Arch+"\n"), 0o600); err != nil {
		return fmt.Errorf("stub compile: %w", err)
	}

	return nil
}

func (s *stubTools) Licenses(_ context.Context, p release.Platform, out string) error {
	s.record("licenses " + p.OS + "/" + p.Arch)

	if s.licenses != nil {
		s.licenses(s.t, out)

		return nil
	}

	for _, name := range []string{"go/LICENSE", "example.com/b/LICENSE", "example.com/a/NOTICE", "example.com/a/LICENSE"} {
		path := filepath.Join(out, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return fmt.Errorf("stub licenses: %w", err)
		}

		// An odd mode: the archive must not keep it.
		if err := os.WriteFile(path, []byte(name), 0o400); err != nil {
			return fmt.Errorf("stub licenses: %w", err)
		}
	}

	return nil
}

func (s *stubTools) record(call string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.calls = append(s.calls, call)
}

// workTree returns a directory with LICENSE and README.md.
func workTree(t *testing.T) string {
	t.Helper()

	root := t.TempDir()
	writeIn(t, root, "LICENSE", []byte("license\n"))
	writeIn(t, root, "README.md", []byte("readme\n"))

	return root
}

func buildOptions(t *testing.T, tools release.Toolchain, outdir string) release.BuildOptions {
	t.Helper()

	return release.BuildOptions{Root: workTree(t), Version: testVersion, OutDir: outdir, Tools: tools}
}

var errStub = errors.New("stub failure")
