package release_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/release"
)

// TestBuildLayout builds a set with stub programs and checks the layout of
// each archive: the tar order, the owner, the mode and the time of each
// entry, and the gzip header. The set passes Verify.
func TestBuildLayout(t *testing.T) {
	t.Parallel()

	tools := newStubTools(t)
	outdir := filepath.Join(t.TempDir(), "out")

	if err := release.Build(t.Context(), buildOptions(t, tools, outdir)); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(outdir)
	if err != nil {
		t.Fatal(err)
	}

	got := make([]string, 0, len(entries))
	for _, e := range entries {
		got = append(got, e.Name())
	}

	want := append([]string{release.SumsName}, release.ArchiveNames(testVersion)...)
	slices.Sort(want)

	if !slices.Equal(got, want) {
		t.Fatalf("the output holds %q, want %q", got, want)
	}

	for _, name := range release.ArchiveNames(testVersion) {
		checkLayout(t, name, readIn(t, outdir, name))
	}

	if err := release.Verify(testVersion, outdir); err != nil {
		t.Errorf("Verify of a built set: %v", err)
	}
}

// TestBuildIsReproducible builds one version twice. The two sets must be
// byte equal, although the second work tree has other file modes.
func TestBuildIsReproducible(t *testing.T) {
	t.Parallel()

	first := filepath.Join(t.TempDir(), "first")
	second := filepath.Join(t.TempDir(), "second")

	if err := release.Build(t.Context(), buildOptions(t, newStubTools(t), first)); err != nil {
		t.Fatal(err)
	}

	opts := buildOptions(t, newStubTools(t), second)
	if err := os.Chmod(filepath.Join(opts.Root, "LICENSE"), 0o400); err != nil {
		t.Fatal(err)
	}

	if err := release.Build(t.Context(), opts); err != nil {
		t.Fatal(err)
	}

	for _, name := range append([]string{release.SumsName}, release.ArchiveNames(testVersion)...) {
		if !bytes.Equal(readIn(t, first, name), readIn(t, second, name)) {
			t.Errorf("%s differs between two builds of one version", name)
		}
	}
}

// TestBuildWritesSums checks that SHA256SUMS holds the lines that sha256sum
// writes: "<sha256>  <name>", in name order, with a final newline.
func TestBuildWritesSums(t *testing.T) {
	t.Parallel()

	outdir := t.TempDir()
	if err := release.Build(t.Context(), buildOptions(t, newStubTools(t), outdir)); err != nil {
		t.Fatal(err)
	}

	names := release.ArchiveNames(testVersion)
	slices.Sort(names)

	var want strings.Builder
	for _, name := range names {
		want.WriteString(sha256Hex(readIn(t, outdir, name)) + "  " + name + "\n")
	}

	if got := string(readIn(t, outdir, release.SumsName)); got != want.String() {
		t.Errorf("SHA256SUMS is\n%s\nwant\n%s", got, want.String())
	}
}

// TestBuildChecksTheRecordFirst proves that the record check runs before any
// build step, and that a refusal of the record check stops the build before
// it writes a file.
func TestBuildChecksTheRecordFirst(t *testing.T) {
	t.Parallel()

	t.Run("order", func(t *testing.T) {
		t.Parallel()

		tools := newStubTools(t)
		if err := release.Build(t.Context(), buildOptions(t, tools, t.TempDir())); err != nil {
			t.Fatal(err)
		}

		calls := tools.Calls()
		if len(calls) == 0 || calls[0] != "record "+testVersion {
			t.Errorf("the calls are %q, want the record check first", calls)
		}
	})

	t.Run("refusal", func(t *testing.T) {
		t.Parallel()

		tools := newStubTools(t)
		tools.recordErr = errStub
		outdir := filepath.Join(t.TempDir(), "out")

		err := release.Build(t.Context(), buildOptions(t, tools, outdir))
		if !errors.Is(err, release.ErrRecordCheck) {
			t.Fatalf("Build returned %v, want ErrRecordCheck", err)
		}

		if calls := tools.Calls(); len(calls) != 1 {
			t.Errorf("the calls are %q, want only the record check", calls)
		}

		if _, err := os.Stat(outdir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Build made %s (stat: %v), want no file", outdir, err)
		}
	})
}

// TestBuildRefusesABadVersion sends a version outside the allowlist to Build
// directly. Build refuses it before any call and writes no file.
func TestBuildRefusesABadVersion(t *testing.T) {
	t.Parallel()

	for _, version := range badVersions() {
		t.Run(strings.ReplaceAll(version, "\n", "_"), func(t *testing.T) {
			t.Parallel()

			tools := newStubTools(t)
			outdir := filepath.Join(t.TempDir(), "out")
			opts := buildOptions(t, tools, outdir)
			opts.Version = version

			if err := release.Build(t.Context(), opts); !errors.Is(err, release.ErrBadVersion) {
				t.Errorf("Build returned %v, want ErrBadVersion", err)
			}

			if calls := tools.Calls(); len(calls) != 0 {
				t.Errorf("Build made the calls %q, want none", calls)
			}

			if _, err := os.Stat(outdir); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("Build made %s (stat: %v), want no file", outdir, err)
			}
		})
	}
}

// TestBuildRefusesAMissingSource removes README.md from the work tree.
func TestBuildRefusesAMissingSource(t *testing.T) {
	t.Parallel()

	opts := buildOptions(t, newStubTools(t), filepath.Join(t.TempDir(), "out"))
	if err := os.Remove(filepath.Join(opts.Root, "README.md")); err != nil {
		t.Fatal(err)
	}

	if err := release.Build(t.Context(), opts); !errors.Is(err, release.ErrMissingSource) {
		t.Errorf("Build returned %v, want ErrMissingSource", err)
	}
}

// TestBuildRefusesALinkInTheStagingDirectory makes the license step write a
// symbolic link. The archive must not hold it.
func TestBuildRefusesALinkInTheStagingDirectory(t *testing.T) {
	t.Parallel()

	tools := newStubTools(t)
	tools.licenses = func(t *testing.T, dir string) {
		t.Helper()

		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Error(err)
		}

		if err := os.Symlink("/etc/passwd", filepath.Join(dir, "LICENSE")); err != nil {
			t.Error(err)
		}
	}

	outdir := t.TempDir()
	if err := release.Build(t.Context(), buildOptions(t, tools, outdir)); err == nil {
		t.Fatal("Build packed a symbolic link")
	}

	for _, name := range release.ArchiveNames(testVersion) {
		if _, err := os.Stat(filepath.Join(outdir, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a failed build left %s (stat: %v)", name, err)
		}
	}
}

func badVersions() []string {
	return []string{
		"", "0.1.0", "v0.1", "v0.1.0-rc1", "v01.2.3", "v0.1.0\nv0.2.0", "../v0.1.0", "v0.1.0 ",
		"v1.2.3/../x", "v" + strings.Repeat("1", 70) + ".0.0",
	}
}

// checkGzipHeader checks the magic bytes, no flag (no name), mtime 0 and the
// flag of the best compression.
func checkGzipHeader(t *testing.T, name string, data []byte) {
	t.Helper()

	if len(data) < 10 || data[0] != 0x1f || data[1] != 0x8b || data[3] != 0 ||
		!bytes.Equal(data[4:8], []byte{0, 0, 0, 0}) || data[8] != 2 {
		t.Errorf("%s: gzip header % x: want no name, mtime 0 and level 9", name, data[:min(10, len(data))])
	}
}

// checkLayout checks the gzip header and each tar entry of one archive.
func checkLayout(t *testing.T, name string, data []byte) {
	t.Helper()

	checkGzipHeader(t, name, data)

	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}

	tr := tar.NewReader(zr)
	children := map[string][]string{}
	seen := map[string]bool{}

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		entry := strings.TrimSuffix(hdr.Name, "/")
		parent := path.Dir(entry)

		if parent != "." && !seen[parent] {
			t.Errorf("%s: %s comes before its directory %s", name, entry, parent)
		}

		seen[entry] = true
		children[parent] = append(children[parent], path.Base(entry))

		checkEntry(t, name, entry, hdr)
	}

	checkOrderAndNames(t, name, children, seen)
}

// checkOrderAndNames checks the name order of each directory and the names
// that each archive holds.
func checkOrderAndNames(t *testing.T, name string, children map[string][]string, seen map[string]bool) {
	t.Helper()

	for parent, list := range children {
		if !slices.IsSorted(list) {
			t.Errorf("%s: the entries of %s are not in name order: %v", name, parent, list)
		}
	}

	for _, want := range []string{
		"opendustpan", "LICENSE", "README.md", "third_party_licenses", "third_party_licenses/go/LICENSE",
	} {
		if !seen[want] {
			t.Errorf("%s: no entry %s", name, want)
		}
	}
}

// checkEntry checks the owner, the time and the mode of one entry.
func checkEntry(t *testing.T, name, entry string, hdr *tar.Header) {
	t.Helper()

	if hdr.Uid != 0 || hdr.Gid != 0 || hdr.Uname != "" || hdr.Gname != "" {
		t.Errorf("%s: %s has owner %d:%d %q:%q, want 0:0 and no names",
			name, entry, hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname)
	}

	if hdr.ModTime.Unix() != 0 {
		t.Errorf("%s: %s has mtime %v, want the epoch", name, entry, hdr.ModTime)
	}

	want := int64(0o644)
	if hdr.Typeflag == tar.TypeDir || entry == "opendustpan" {
		want = 0o755
	}

	if hdr.Mode != want {
		t.Errorf("%s: %s has mode %o, want %o", name, entry, hdr.Mode, want)
	}
}
