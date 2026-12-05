package release_test

import (
	"archive/tar"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/release"
)

// verifyCase is one set that Verify must accept or refuse.
type verifyCase struct {
	name    string
	version string
	archive func(t *testing.T) []byte      // the bytes of the linux/amd64 archive; nil for a good one
	edit    func(t *testing.T, dir string) // a change of the files after the set is written
	want    error                          // the kind of the refusal; nil when the set passes
	text    string                         // a text that the refusal holds
}

func withEntries(entries []entry) func(t *testing.T) []byte {
	return func(t *testing.T) []byte {
		t.Helper()

		return packArchive(t, entries)
	}
}

func withBytes(data func(t *testing.T) []byte) func(t *testing.T) []byte {
	return data
}

func removeFile(name string) func(t *testing.T, dir string) {
	return func(t *testing.T, dir string) {
		t.Helper()

		if err := os.Remove(filepath.Join(dir, name)); err != nil {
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

func appendToFile(name string) func(t *testing.T, dir string) {
	return func(t *testing.T, dir string) {
		t.Helper()

		writeIn(t, dir, name, append(readIn(t, dir, name), 'x'))
	}
}

// editSums changes the lines of SHA256SUMS.
func editSums(change func(lines []string) []string) func(t *testing.T, dir string) {
	return func(t *testing.T, dir string) {
		t.Helper()

		lines := strings.Split(strings.TrimSuffix(string(readIn(t, dir, release.SumsName)), "\n"), "\n")
		writeIn(t, dir, release.SumsName, []byte(strings.Join(change(lines), "\n")+"\n"))
	}
}

func writeSums(data string) func(t *testing.T, dir string) {
	return func(t *testing.T, dir string) {
		t.Helper()

		writeIn(t, dir, release.SumsName, []byte(data))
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

func replaceWithDir(name string) func(t *testing.T, dir string) {
	return func(t *testing.T, dir string) {
		t.Helper()

		removeFile(name)(t, dir)

		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

// basicCases are the cases of the set: the version, the files and
// SHA256SUMS.
func basicCases() []verifyCase {
	zeros := strings.Repeat("0", 64)

	return []verifyCase{
		{"a good set", testVersion, nil, nil, nil, ""},
		{"a version with no patch number", "v1.2", nil, nil, release.ErrBadVersion, ""},
		{"a version with a suffix", "v1.2.3-rc1", nil, nil, release.ErrBadVersion, ""},
		{"a version with a newline", "v1.2.3\nv1.2.4", nil, nil, release.ErrBadVersion, ""},
		{"an empty version", "", nil, nil, release.ErrBadVersion, ""},
		{"a version with a path", "v1.2.3/..", nil, nil, release.ErrBadVersion, ""},
		{"a missing archive", testVersion, nil, removeFile(testArchive), release.ErrMissingFile, testArchive},
		{"a missing SHA256SUMS", testVersion, nil, removeFile("SHA256SUMS"), release.ErrMissingFile, "SHA256SUMS"},
		{
			"a file that is not in the set",
			testVersion,
			nil,
			addFile("extra.txt"),
			release.ErrUnexpectedFile,
			"extra.txt",
		},
		{"a hidden file", testVersion, nil, addFile(".hidden"), release.ErrUnexpectedFile, ".hidden"},
		{
			"a file with a newline in its name", testVersion, nil, addFile("a\nrelease-verify: forged"),
			release.ErrUnexpectedFile, `"a\nrelease-verify: forged"`,
		},
		{
			"an archive that is a directory",
			testVersion,
			nil,
			replaceWithDir(testArchive),
			release.ErrMissingFile,
			testArchive,
		},
		{
			"an archive that is a symbolic link",
			testVersion,
			nil,
			replaceWithLink(testArchive),
			release.ErrMissingFile,
			testArchive,
		},
		{
			"a SHA256SUMS that is a symbolic link",
			testVersion,
			nil,
			replaceWithLink("SHA256SUMS"),
			release.ErrMissingFile,
			"SHA256SUMS",
		},
		{
			"a SHA256SUMS with a missing entry", testVersion, nil,
			editSums(func(l []string) []string { return l[1:] }), release.ErrSumsNoEntry, "",
		},
		{"an empty SHA256SUMS", testVersion, nil, writeSums(""), release.ErrSumsNoEntry, ""},
		{"a SHA256SUMS of one newline", testVersion, nil, writeSums("\n"), release.ErrSumsEntry, ""},
		{
			"a SHA256SUMS with an extra entry", testVersion, nil,
			editSums(func(l []string) []string { return append(l, zeros+"  other.tar.gz") }), release.ErrSumsEntry, "",
		},
		{
			"a SHA256SUMS with a path entry",
			testVersion,
			nil,
			editSums(
				func(l []string) []string { return append(l, zeros+"  ../"+testArchive) },
			),
			release.ErrSumsEntry,
			"",
		},
		{
			"a SHA256SUMS with a repeated entry", testVersion, nil,
			editSums(func(l []string) []string { return append(l, l[0]) }), release.ErrSumsEntry, "",
		},
		{
			"a SHA256SUMS with a carriage return", testVersion, nil,
			editSums(func(l []string) []string { l[1] += "\r"; return l }), release.ErrSumsEntry, "",
		},
		{
			"a SHA256SUMS with a NUL byte", testVersion, nil,
			editSums(func(l []string) []string { l[0] += "\x00junk"; return l }), release.ErrSumsEntry, "",
		},
		{
			"a SHA256SUMS with uppercase hex", testVersion, nil,
			editSums(func(l []string) []string { l[0] = strings.ToUpper(l[0][:64]) + l[0][64:]; return l }),
			release.ErrSumsEntry, "",
		},
		{
			"a SHA256SUMS with one space", testVersion, nil,
			editSums(func(l []string) []string { l[0] = strings.Replace(l[0], "  ", " ", 1); return l }),
			release.ErrSumsEntry, "",
		},
		{
			"a SHA256SUMS with a BSD tag line", testVersion, nil,
			editSums(func(l []string) []string { return append(l, "SHA256 ("+testArchive+") = "+zeros) }),
			release.ErrSumsEntry, "",
		},
		{
			"a SHA256SUMS that is too large", testVersion, nil,
			writeSums(strings.Repeat("#", 20<<10)), release.ErrSumsEntry, "",
		},
		{"a changed archive", testVersion, nil, appendToFile(testArchive), release.ErrChecksum, testArchive},
	}
}

// contentCases are the cases of the bytes and the entries of one archive.
func contentCases() []verifyCase {
	good := goodEntries(testVersion)
	content := release.ErrArchiveContent

	return []verifyCase{
		{
			"a binary with another stamp",
			testVersion,
			withEntries(goodEntries("v1.2.4")),
			nil,
			release.ErrStamp,
			testArchive,
		},
		{
			"a binary with a longer stamp",
			testVersion,
			withEntries(goodEntries("v1.2.30")),
			nil,
			release.ErrStamp,
			testArchive,
		},
		{
			"a binary with a dot and a digit after the stamp",
			testVersion,
			withEntries(goodEntries("v1.2.3.1")),
			nil,
			release.ErrStamp,
			"",
		},
		{"a binary with a stamp at its end", testVersion, withEntries(append(without(good, "opendustpan"),
			fileEntry("opendustpan", "x v1.2.3", 0o755))), nil, nil, ""},
		{"a binary with a stamp and a dot at its end", testVersion, withEntries(append(without(good, "opendustpan"),
			fileEntry("opendustpan", "x v1.2.3.", 0o755))), nil, nil, ""},
		{
			"an archive with no LICENSE",
			testVersion,
			withEntries(without(good, "LICENSE")),
			nil,
			content,
			"has no LICENSE",
		},
		{
			"an archive with no binary",
			testVersion,
			withEntries(without(good, "opendustpan")),
			nil,
			content,
			"has no opendustpan binary",
		},
		{
			"an archive with no third party license file", testVersion,
			withEntries(without(good, "third_party_licenses/example.com/mod/LICENSE")), nil,
			content, "has no file in third_party_licenses",
		},
		{"an empty archive", testVersion, withEntries(nil), nil, content, "is empty"},
		{
			"an entry with a parent directory part",
			testVersion,
			withEntries(plus(fileEntry("third_party_licenses/../../evil", "x", 0o644))),
			nil,
			content,
			"",
		},
		{
			"an entry that starts with the parent directory",
			testVersion,
			withEntries(plus(fileEntry("../evil", "x", 0o644))),
			nil,
			content,
			"",
		},
		{
			"an entry with a dot part",
			testVersion,
			withEntries(plus(fileEntry("third_party_licenses/./LICENSE", "x", 0o644))),
			nil,
			content,
			"",
		},
		{"an absolute entry", testVersion, withEntries(plus(fileEntry("/etc/evil", "x", 0o644))), nil, content, ""},
		{
			"a file outside the allowlist",
			testVersion,
			withEntries(plus(fileEntry("install.sh", "x", 0o755))),
			nil,
			content,
			"install.sh",
		},
		{
			"a symbolic link",
			testVersion,
			withEntries(plus(linkEntry("third_party_licenses/link", "/etc/passwd", tar.TypeSymlink))),
			nil,
			content,
			"",
		},
		{
			"a hard link",
			testVersion,
			withEntries(plus(linkEntry("third_party_licenses/link", "LICENSE", tar.TypeLink))),
			nil,
			content,
			"",
		},
		{
			"a device",
			testVersion,
			withEntries(plus(entry{"third_party_licenses/dev", "", 0o644, tar.TypeChar, ""})),
			nil,
			content,
			"",
		},
		{
			"a fifo",
			testVersion,
			withEntries(plus(entry{"third_party_licenses/fifo", "", 0o644, tar.TypeFifo, ""})),
			nil,
			content,
			"",
		},
		{
			"a name with a newline",
			testVersion,
			withEntries(plus(fileEntry("third_party_licenses/a\nLICENSE", "x", 0o644))),
			nil,
			content,
			`\n`,
		},
		{
			"a name with a space",
			testVersion,
			withEntries(plus(fileEntry("third_party_licenses/a LICENSE", "x", 0o644))),
			nil,
			content,
			"",
		},
		{
			"a repeated entry",
			testVersion,
			withEntries(plus(fileEntry("opendustpan", "x", 0o755))),
			nil,
			content,
			"twice",
		},
		{
			"a repeated directory",
			testVersion,
			withEntries(plus(dirEntry("third_party_licenses/"))),
			nil,
			content,
			"twice",
		},
		{
			"a directory named LICENSE",
			testVersion,
			withEntries(append(without(good, "LICENSE"), dirEntry("LICENSE"))),
			nil,
			content,
			"",
		},
		{
			"a directory named README.md",
			testVersion,
			withEntries(append(without(good, "README.md"), dirEntry("README.md"))),
			nil,
			content,
			"",
		},
		{
			"a directory named opendustpan",
			testVersion,
			withEntries(append(without(good, "opendustpan"), dirEntry("opendustpan"))),
			nil,
			content,
			"",
		},
		{
			"a file named third_party_licenses",
			testVersion,
			withEntries(append(without(
				without(good, "third_party_licenses"),
				"third_party_licenses/example.com/mod/LICENSE",
			), fileEntry("third_party_licenses", "x", 0o644))),
			nil,
			content,
			"",
		},
		{"a file that is not gzip", testVersion, withBytes(func(t *testing.T) []byte {
			t.Helper()

			return packTar(t, goodEntries(testVersion))
		}), nil, content, "not a gzip file"},
		{"a gzip file that is not tar", testVersion, withBytes(func(t *testing.T) []byte {
			t.Helper()

			return gzipBytes(t, []byte(strings.Repeat("not a tar file ", 100)))
		}), nil, content, ""},
		{"a truncated gzip file", testVersion, withBytes(func(t *testing.T) []byte {
			t.Helper()

			raw := packArchive(t, goodEntries(testVersion))

			return raw[:len(raw)-6]
		}), nil, content, ""},
		{"a gzip file with junk after it", testVersion, withBytes(func(t *testing.T) []byte {
			t.Helper()

			return append(packArchive(t, goodEntries(testVersion)), []byte("junk")...)
		}), nil, content, ""},
		{"a gzip file with a damaged checksum", testVersion, withBytes(func(t *testing.T) []byte {
			t.Helper()

			raw := packArchive(t, goodEntries(testVersion))
			raw[len(raw)-8] ^= 0xff

			return raw
		}), nil, content, ""},
	}
}

// TestVerifyRefusesBadInput sends each hostile or corrupt set directly to
// Verify, as if no other layer had checked it.
func TestVerifyRefusesBadInput(t *testing.T) {
	t.Parallel()

	for _, tt := range append(basicCases(), contentCases()...) {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var data []byte
			if tt.archive != nil {
				data = tt.archive(t)
			}

			dir := writeSet(t, data)
			if tt.edit != nil {
				tt.edit(t, dir)
			}

			checkVerify(t, tt, release.Verify(tt.version, dir))

			// Verify never runs the binary of an archive.
			if _, err := os.Stat(filepath.Join(dir, "ran")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the binary ran (stat: %v)", err)
			}
		})
	}
}

func checkVerify(t *testing.T, tt verifyCase, err error) {
	t.Helper()

	if tt.want == nil {
		if err != nil {
			t.Fatalf("Verify of a good set: %v", err)
		}

		return
	}

	if !errors.Is(err, tt.want) {
		t.Fatalf("Verify returned %v, want %v", err, tt.want)
	}

	if !strings.Contains(err.Error(), tt.text) {
		t.Errorf("Verify said %q, want %q", err, tt.text)
	}

	if strings.ContainsAny(err.Error(), "\n\r\x00") {
		t.Errorf("Verify said %q, which holds a control character", err)
	}
}

// TestVerifyRefusesAMissingDirectory sends a path that is no directory.
func TestVerifyRefusesAMissingDirectory(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "file")
	writeIn(t, filepath.Dir(file), "file", nil)

	for _, dir := range []string{filepath.Join(t.TempDir(), "missing"), file, ""} {
		if err := release.Verify(testVersion, dir); !errors.Is(err, release.ErrMissingFile) {
			t.Errorf("Verify(%q) returned %v, want ErrMissingFile", dir, err)
		}
	}
}

// TestVerifyFindsAStampAcrossReads puts the stamp at each place around the
// read size of the copy, so that a stamp split between two reads is found
// and a longer version split between two reads is refused.
func TestVerifyFindsAStampAcrossReads(t *testing.T) {
	t.Parallel()

	for _, pad := range []int{32*1024 - 8, 32*1024 - 6, 32*1024 - 5, 32*1024 - 1, 32 * 1024} {
		for _, tail := range []struct {
			text string
			want error
		}{{"\"", nil}, {"0", release.ErrStamp}, {".4", release.ErrStamp}, {".x", nil}, {"\n", nil}} {
			body := strings.Repeat("x", pad) + testVersion + tail.text + strings.Repeat("y", 100)
			entries := append(without(goodEntries(testVersion), "opendustpan"), fileEntry("opendustpan", body, 0o755))
			dir := writeSet(t, packArchive(t, entries))

			if err := release.Verify(testVersion, dir); !errors.Is(err, tail.want) {
				t.Errorf("pad %d, tail %q: Verify returned %v, want %v", pad, tail.text, err, tail.want)
			}
		}
	}
}

// TestVerifyBoundsTheInput passes each bound of Verify with a small set.
func TestVerifyBoundsTheInput(t *testing.T) {
	t.Parallel()

	dir := writeSet(t, nil)
	sums := int64(len(readIn(t, dir, release.SumsName)))
	archive := int64(len(readIn(t, dir, testArchive)))
	unpacked := int64(len(packTar(t, goodEntries(testVersion))))
	entries := len(goodEntries(testVersion))

	exact := release.Limits{Sums: sums, Archive: archive, Unpacked: unpacked, Entries: entries}
	if err := release.VerifyWithin(testVersion, dir, exact); err != nil {
		t.Fatalf("Verify at the bounds: %v", err)
	}

	tests := []struct {
		name string
		err  error
		text string
	}{
		{
			"SHA256SUMS",
			release.VerifyWithin(
				testVersion,
				dir,
				release.Limits{Sums: sums - 1, Archive: archive, Unpacked: unpacked, Entries: entries},
			),
			"larger than",
		},
		{
			"archive",
			release.VerifyWithin(
				testVersion,
				dir,
				release.Limits{Sums: sums, Archive: archive - 1, Unpacked: unpacked, Entries: entries},
			),
			"larger than",
		},
		{
			"unpacked",
			release.VerifyWithin(
				testVersion,
				dir,
				release.Limits{Sums: sums, Archive: archive, Unpacked: unpacked - 1, Entries: entries},
			),
			"unpacks to more than",
		},
		{
			"entries",
			release.VerifyWithin(
				testVersion,
				dir,
				release.Limits{Sums: sums, Archive: archive, Unpacked: unpacked, Entries: entries - 1},
			),
			"more than",
		},
	}

	for _, tt := range tests {
		if tt.err == nil || !strings.Contains(tt.err.Error(), tt.text) {
			t.Errorf("%s: Verify returned %v, want a refusal with %q", tt.name, tt.err, tt.text)
		}
	}
}
