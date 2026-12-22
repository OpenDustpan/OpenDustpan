package fileset_test

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/pkg/source/fileset"
)

// longLinks returns links whose paths together are larger than a manifest.
func longLinks() []member {
	part := strings.Repeat("<", 250)
	base := strings.Repeat(part+"/", 15)

	const links = 5000

	members := make([]member, 0, links+1)
	members = append(members, file("a", ""))

	for i := range links {
		members = append(members, link(base+string(rune('a'+i%26))+strings.Repeat("b", i/26), "a"))
	}

	return members
}

// TestConvertMemory sends a small archive with long names. Not parallel: it
// reads the counter of all allocations.
//
//nolint:paralleltest // See above.
func TestConvertMemory(t *testing.T) {
	archive := archiveOf(t, longLinks()...)
	out := spool(t)

	var before, after runtime.MemStats

	runtime.ReadMemStats(&before)

	_, err := fileset.Convert(bytes.NewReader(archive), out, io.Discard, producer(), fileset.DefaultLimits())

	runtime.ReadMemStats(&after)

	if !errors.Is(err, fileset.ErrLimit) {
		t.Errorf("Convert = %v, want ErrLimit", err)
	}

	if got := after.TotalAlloc - before.TotalAlloc; got > 100<<20 {
		t.Errorf("Convert allocated %d bytes for an archive of %d", got, len(archive))
	}
}

// TestConvertStopsEarly checks that no content of an entry with a bad name, and
// none after a bad link, reaches the spool.
func TestConvertStopsEarly(t *testing.T) {
	t.Parallel()

	cases := map[string][]member{
		"path":   {file("../a", "x")},
		"link":   {link("../l", "a"), file("a", "x")},
		"target": {link("l", "/a"), file("a", "x")},
	}

	for name, members := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var spooled counter

			archive := bytes.NewReader(archiveOf(t, members...))

			_, err := fileset.Convert(archive, &spooled, io.Discard, producer(), fileset.DefaultLimits())
			if !errors.Is(err, fileset.ErrArchive) || spooled.n != 0 {
				t.Errorf("Convert = %v with %d bytes in the spool, want ErrArchive with 0", err, spooled.n)
			}
		})
	}
}

// TestConvertLongHeader sends many extended headers for one entry.
func TestConvertLongHeader(t *testing.T) {
	t.Parallel()

	raw := tarOf(t, file("é", "x"))
	raw = append(bytes.Repeat(raw[:1024], 20), raw...)

	_, _, err := convert(t, gzipped(t, raw), fileset.DefaultLimits())
	if !errors.Is(err, fileset.ErrArchive) || !strings.Contains(err.Error(), "too long") {
		t.Errorf("Convert = %v, want a header that is too long", err)
	}
}

// TestLargeLimits checks that no limit of an operator makes a panic.
func TestLargeLimits(t *testing.T) {
	t.Parallel()

	archive := archiveOf(t, file("a", "x"))
	huge := fileset.Limits{
		Manifest: math.MaxInt64, Content: math.MaxInt64, File: math.MaxInt64, Entries: math.MaxInt,
	}

	made, _, err := convert(t, archive, huge)
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}

	low := fileset.Limits{Manifest: math.MinInt64, Content: math.MinInt64, File: math.MinInt64, Entries: math.MinInt}
	if _, _, err = convert(t, archive, low); !errors.Is(err, fileset.ErrLimit) {
		t.Errorf("Convert with negative limits = %v, want ErrLimit", err)
	}

	// 8 GiB does not fit in the size field of a tar header.
	raw := []byte(strings.Replace(string(made.Manifest()), `"size":1`, `"size":8589934592`, 1))
	if _, err = fileset.Read(raw, digest(raw), huge); !errors.Is(err, fileset.ErrLimit) {
		t.Errorf("Read of a file of 8 GiB = %v, want ErrLimit", err)
	}
}

type shortWriter struct{ broken }

func (shortWriter) Write([]byte) (int, error) { return 0, nil }

// TestWriteCause checks that a failed write is not reported as bad data.
func TestWriteCause(t *testing.T) {
	t.Parallel()

	archive := bytes.NewReader(archiveOf(t, file("a", "x")))

	_, err := fileset.Convert(archive, shortWriter{broken: broken{}}, io.Discard, producer(), fileset.DefaultLimits())
	if !errors.Is(err, io.ErrShortWrite) || errors.Is(err, fileset.ErrArchive) {
		t.Errorf("Convert = %v, want only ErrShortWrite", err)
	}

	err = fileset.CopyContent(broken{}, strings.NewReader("x"), 1)
	if !errors.Is(err, errBroken) || errors.Is(err, fileset.ErrCorrupt) {
		t.Errorf("CopyContent = %v, want only the cause", err)
	}
}

func TestLinkCause(t *testing.T) {
	t.Parallel()

	device := &fs.PathError{Op: "statat", Path: "secret", Err: syscall.EMFILE}
	if err := fileset.CheckedLink(device); !errors.Is(err, syscall.EMFILE) || errors.Is(err, fileset.ErrCorrupt) {
		t.Errorf("CheckedLink(%v) = %v, want only the cause", device, err)
	}

	missing := &fs.PathError{Op: "statat", Path: "secret", Err: syscall.ENOENT}
	if err := fileset.CheckedLink(missing); !errors.Is(err, fileset.ErrCorrupt) {
		t.Errorf("CheckedLink(%v) = %v, want ErrCorrupt", missing, err)
	}
}

// TestUnpackErrorsHoldNoPath fails each write on a name that is there already.
func TestUnpackErrorsHoldNoPath(t *testing.T) {
	t.Parallel()

	secretLink := []fileset.Entry{{Path: "secret", Mode: fileset.Symlink, Size: 0, SHA256: "", Target: "secret"}}

	cases := map[string]struct {
		entries []fileset.Entry
		dirs    []string
		body    string
	}{
		"directory": {nil, []string{"secret"}, ""},
		"file":      {fileAt("secret"), nil, "x"},
		"link":      {secretLink, nil, ""},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			root := openRoot(t)
			if err := root.WriteFile("secret", nil, 0o600); err != nil {
				t.Fatal(err)
			}

			err := unpackForged(root, tc.entries, tc.dirs, tc.body)
			if !errors.Is(err, os.ErrExist) || strings.Contains(err.Error(), "secret") {
				t.Errorf("Unpack = %v, want ErrExist with no path", err)
			}
		})
	}
}

// TestUnpackModes checks the modes with a strict umask. Not parallel: the umask
// belongs to the process.
//
//nolint:paralleltest // See above.
func TestUnpackModes(t *testing.T) {
	defer syscall.Umask(syscall.Umask(0o077))

	set, raw := mustConvert(t, file("d/a", "x"), script("d/b", "y"))
	root := openRoot(t)

	if err := set.Unpack(bytes.NewReader(raw), root); err != nil {
		t.Fatal(err)
	}

	for name, want := range map[string]os.FileMode{"d": 0o755, "d/a": 0o644, "d/b": 0o755} {
		info, err := root.Stat(name)
		if err != nil || info.Mode().Perm() != want {
			t.Errorf("Stat(%q) = %v, %v, want the mode %o", name, info, err, want)
		}
	}
}
