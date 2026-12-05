package releaserecord_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func archivePlatforms() []string {
	return []string{"linux_amd64", "linux_arm64", "darwin_amd64", "darwin_arm64"}
}

// TestReleaseArchivesAreReproducible is the end-to-end test of the release
// tool, and the only test of the package that builds the server. It builds
// the release archives of a test version twice in a temporary copy of the
// work tree and checks the layout of each archive: the tar order, the owner,
// the mode and the time of each entry, and the gzip header. The two builds
// must give byte equal archives and SHA256SUMS, and both sets pass the verify
// step. Then it installs the archive of the host from the first set and
// starts the server. The copy gets a line in the release record for the test
// version. The tests of internal/release check the same layout with stub
// programs.
func TestReleaseArchivesAreReproducible(t *testing.T) {
	t.Parallel()

	if testing.Short() {
		t.Skip("the test builds four platforms twice")
	}

	tree := t.TempDir()
	copyWorkTree(t, tree)
	extendRecord(t, tree, installTestVersion)

	first := filepath.Join(t.TempDir(), "first")
	second := filepath.Join(t.TempDir(), "second")

	for _, outdir := range []string{first, second} {
		for _, step := range []string{"build", "verify"} {
			if out, err := runInTree(t, tree, step, installTestVersion, outdir); err != nil {
				t.Fatalf("release %s: %v\n%s", step, err, out)
			}
		}
	}

	checkSameSets(t, first, second)

	t.Run("the archive of the host installs and starts the server", func(t *testing.T) {
		t.Parallel()

		checkInstall(t, first)
	})
}

// checkSameSets checks that the two sets hold the same five files, byte
// equal, and checks the layout of each archive.
func checkSameSets(t *testing.T, first, second string) {
	t.Helper()

	names := make([]string, 0, 1+len(archivePlatforms()))
	names = append(names, "SHA256SUMS")

	for _, platform := range archivePlatforms() {
		names = append(names, "opendustpan_"+installTestVersion+"_"+platform+".tar.gz")
	}

	for _, dir := range []string{first, second} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}

		if len(entries) != len(names) {
			t.Errorf("the output holds %d files, want %d: %v", len(entries), len(names), entries)
		}
	}

	for _, name := range names {
		a := readIn(t, first, name)
		b := readIn(t, second, name)

		if !bytes.Equal(a, b) {
			t.Errorf("%s differs between two builds of one version", name)
		}

		if name != "SHA256SUMS" {
			checkArchiveLayout(t, name, a)
		}
	}
}

// checkArchiveGzipHeader checks the header of the gzip stream: the magic
// bytes, no name, no time, and the flag of level 9.
func checkArchiveGzipHeader(t *testing.T, name string, data []byte) {
	t.Helper()

	if len(data) < 10 || data[0] != 0x1f || data[1] != 0x8b || data[3] != 0 ||
		!bytes.Equal(data[4:8], []byte{0, 0, 0, 0}) || data[8] != 2 {
		t.Errorf("%s: gzip header % x: want no name, mtime 0 and level 9 (gzip -n -9)",
			name, data[:min(10, len(data))])
	}
}

// checkArchiveLayout checks the gzip header and each tar entry of one archive.
func checkArchiveLayout(t *testing.T, name string, data []byte) {
	t.Helper()

	checkArchiveGzipHeader(t, name, data)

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

		checkArchiveEntry(t, name, entry, hdr)
	}

	for parent, list := range children {
		if !slices.IsSorted(list) {
			t.Errorf("%s: the entries of %s are not in name order: %v", name, parent, list)
		}
	}

	for _, want := range []string{"opendustpan", "LICENSE", "README.md", "third_party_licenses"} {
		if !seen[want] {
			t.Errorf("%s: no entry %s", name, want)
		}
	}
}

// checkArchiveEntry checks the owner, the time and the mode of one entry.
func checkArchiveEntry(t *testing.T, name, entry string, hdr *tar.Header) {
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

	if hdr.Mode&0o777 != want {
		t.Errorf("%s: %s has mode %o, want %o", name, entry, hdr.Mode&0o777, want)
	}
}

// copyWorkTree copies the files of the work tree that the build needs to the
// directory dst and makes it a Git repository.
func copyWorkTree(t *testing.T, dst string) {
	t.Helper()

	if out, err := run(exec.CommandContext(t.Context(), "git", "init", "--quiet"), dst); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}

	list := exec.CommandContext(t.Context(), "git", "ls-files", "-co", "--exclude-standard", "-z")
	list.Dir = "../.."

	out, err := list.Output()
	if err != nil {
		t.Fatalf("git ls-files: %v", err)
	}

	srcRoot := openRootOf(t, "../..")
	defer closeRoot(t, srcRoot)

	dstRoot := openRootOf(t, dst)
	defer closeRoot(t, dstRoot)

	for name := range strings.SplitSeq(string(out), "\x00") {
		if needsForBuild(name) {
			copyFile(t, srcRoot, dstRoot, name)
		}
	}
}

// copyFile copies one regular file with its permission bits. It skips a file
// that is gone from the work tree and a link.
func copyFile(t *testing.T, src, dst *os.Root, name string) {
	t.Helper()

	info, err := src.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return
	}

	data, err := src.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}

	if err := dst.MkdirAll(path.Dir(name), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := dst.WriteFile(name, data, info.Mode().Perm()); err != nil {
		t.Fatal(err)
	}
}

// needsForBuild reports whether the release build reads the file.
func needsForBuild(name string) bool {
	if name == "" {
		return false
	}

	if !strings.Contains(name, "/") {
		return true
	}

	for _, prefix := range []string{"scripts/", "cmd/", "internal/", "pkg/"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}

	return false
}

// extendRecord adds the lines of version to the release record of the tree
// at dir, from the migration files of the tree.
func extendRecord(t *testing.T, dir, version string) {
	t.Helper()

	root := openRootOf(t, dir)
	defer closeRoot(t, root)

	record, err := root.ReadFile("internal/releaserecord/shipped.txt")
	if err != nil {
		t.Fatal(err)
	}

	var lines strings.Builder

	lines.Write(record)

	for _, dialect := range []string{"sqlite", "postgres"} {
		files, err := fs.Glob(root.FS(), "internal/store/"+dialect+"/migrations/[0-9]*.sql")
		if err != nil {
			t.Fatal(err)
		}

		for _, file := range files {
			data, err := root.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}

			sum := sha256.Sum256(data)
			lines.WriteString(version + " " + dialect + " " + path.Base(file) + " " + hex.EncodeToString(sum[:]) + "\n")
		}
	}

	if err := root.WriteFile("internal/releaserecord/shipped.txt", []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// runInTree runs the step of the release tool (go run ./cmd/release <step>) in
// dir with the Go caches of the test process. The build of the other
// platforms may need modules that the cache of the test process does not
// hold, so the Go tool may download them.
func runInTree(t *testing.T, dir, step, version, outdir string) (string, error) {
	t.Helper()

	out, err := exec.CommandContext(t.Context(), "go", "env", "GOCACHE", "GOMODCACHE").Output()
	if err != nil {
		t.Fatalf("go env: %v", err)
	}

	goEnv := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(goEnv) != 2 {
		t.Fatalf("go env gave %q, want two lines", out)
	}

	env := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "GOTOOLCHAIN=local",
		"GOCACHE=" + goEnv[0], "GOMODCACHE=" + goEnv[1],
	}

	// An argument list, with no shell. The values are fixed strings and
	// temporary directories of the test.
	cmd := exec.CommandContext( //nolint:gosec // See the comment above.
		t.Context(), "go", "run", "./cmd/release", step, version, outdir,
	)
	cmd.Dir = dir
	cmd.Env = env

	combined, err := cmd.CombinedOutput()

	return string(combined), err
}
