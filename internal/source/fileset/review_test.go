package fileset_test

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/internal/source/fileset"
	"opendustpan.org/opendustpan/internal/testchild"
)

// longLinks returns count links with paths of about 3,800 bytes.
func longLinks(count int) []member {
	base := strings.Repeat(strings.Repeat("<", 250)+"/", 15)

	members := make([]member, 0, count+1)
	members = append(members, file("a", ""))

	for i := range count {
		up := strings.Repeat("../", 15)
		members = append(members, link(fmt.Sprintf("%s%d", base, i), up+"a"))
	}

	return members
}

// longOwners returns files and links with short names in long extended headers.
func longOwners() []member {
	const files = 5000

	members := make([]member, 0, files)

	for i := range files {
		m := file(fmt.Sprintf("\u00e9%d", i), "")
		if i%2 == 1 {
			m = link(m.hdr.Name, "\u00e90")
		}

		m.hdr.Uname = strings.Repeat("u", 14_000)
		members = append(members, m)
	}

	return members
}

// liveHeap returns the size in MiB of all objects that are in use.
func liveHeap() float64 {
	// The size must not count objects that are not in use. This call collects them.
	debug.FreeOSMemory()

	var m runtime.MemStats

	runtime.ReadMemStats(&m)

	return float64(m.HeapAlloc) / (1 << 20)
}

// allocated returns the size in MiB of all objects that the process ever made.
func allocated() float64 {
	var m runtime.MemStats

	runtime.ReadMemStats(&m)

	return float64(m.TotalAlloc) / (1 << 20)
}

// heapSpool records the largest live heap that Convert has when it writes the
// tar file. No name is in use by the archive reader at that time.
type heapSpool struct{ live float64 }

func (h *heapSpool) Write(p []byte) (int, error) {
	if h.live == 0 {
		h.live = liveHeap()
	}

	return len(p), nil
}

// alone reports whether the test runs in a process of its own. If it does not,
// alone runs it again in a child process: the test measures or changes something
// that belongs to the whole process.
func alone(t *testing.T) bool {
	t.Helper()

	const marker = "DUSTPAN_TEST_ALONE"

	if os.Getenv(marker) != "" {
		return true
	}

	out, err := testchild.Run(t, "^"+t.Name()+"$", marker+"=1")

	// A filter that matches no test gives no error, so the output must name the test.
	if err != nil || !strings.Contains(out, "--- PASS: "+t.Name()+" ") {
		t.Errorf("the test in its own process: %v\n%s", err, out)
	}

	return false
}

// TestConvertMemory sends small archives with long names. Each case runs in its
// own process, because it reads the counters of the whole process.
func TestConvertMemory(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		archive     []byte
		alloc, live float64
		want        error
	}{
		{"names above the limit", archiveOf(t, longLinks(5000)...), 60, 0, fileset.ErrLimit},
		// Between the 112 to 161 MiB of correct code and the 329 MiB or more of an
		// encoder that writes six bytes for each "<". The race detector drops
		// pooled buffers at random, so the count changes between two runs.
		{"names below the limit", archiveOf(t, longLinks(1000)...), 250, 0, nil},
		{"long headers", archiveOf(t, longOwners()...), 0, 30, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if !alone(t) {
				return
			}

			var out heapSpool

			content := spool(t)
			live, before := liveHeap(), allocated()

			_, err := fileset.Convert(
				bytes.NewReader(tc.archive), content, &out, producer(), fileset.DefaultLimits(),
			)
			alloc := allocated() - before

			if !errors.Is(err, tc.want) {
				t.Errorf("Convert = %v, want %v", err, tc.want)
			}

			t.Logf("allocated %.0f MiB, live %.0f MiB more", alloc, out.live-live)

			if tc.alloc != 0 && alloc > tc.alloc {
				t.Errorf("Convert allocated %.0f MiB, want at most %.0f", alloc, tc.alloc)
			}

			if tc.live != 0 && out.live > live+tc.live {
				t.Errorf("Convert holds %.0f MiB more, want at most %.0f", out.live-live, tc.live)
			}
		})
	}
}

// TestConvertDirectoryNames checks that the names of directories, which are not
// in the manifest, do not count against its limit.
func TestConvertDirectoryNames(t *testing.T) {
	t.Parallel()

	const (
		chains = 20
		depth  = 14
	)

	members := make([]member, 0, chains*(depth+1))
	size := 0

	for i := range chains {
		name := fmt.Sprintf("d%d", i)
		for range depth {
			name += "/" + strings.Repeat("n", 250)
			size += len(name)
			members = append(members, dir(name))
		}

		members = append(members, file(name+"/x", ""))
	}

	l := fileset.DefaultLimits()
	l.Manifest = int64(size / 2)

	if _, _, err := convert(t, archiveOf(t, members...), l); err != nil {
		t.Errorf("Convert: %v", err)
	}
}

// TestConvertLongestNames sends a long path and a long target in one entry, in
// the format that needs the most header bytes, after the longest padding.
func TestConvertLongestNames(t *testing.T) {
	t.Parallel()

	part := strings.Repeat("p", 250) + "/"
	long := strings.Repeat(part, 15) + strings.Repeat("q", 250)
	path := strings.Repeat(part, 16) + strings.Repeat("r", 80)
	l := link(path, strings.Repeat("../", 16)+long)
	l.hdr.Format = tar.FormatGNU

	if len(path) != 4096 {
		t.Fatalf("the path has %d bytes, want 4096", len(path))
	}

	made, raw := mustConvert(t, file(long, "x"), l)

	set, err := fileset.Read(made.Manifest(), made.Digest(), fileset.DefaultLimits())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	if err = set.Unpack(bytes.NewReader(raw), openRoot(t)); err != nil {
		t.Errorf("Unpack: %v", err)
	}
}

// TestConvertDirectorySize sends a directory whose header has a size.
func TestConvertDirectorySize(t *testing.T) {
	t.Parallel()

	raw := tarOf(t, dir("d"))
	copy(raw[124:], "00000001000")
	copy(raw[148:], "        ")

	sum := 0
	for _, b := range raw[:512] {
		sum += int(b)
	}

	copy(raw[148:], fmt.Sprintf("%06o\x00 ", sum))

	_, _, err := convert(t, gzipped(t, raw), fileset.DefaultLimits())
	if !errors.Is(err, fileset.ErrArchive) || !strings.Contains(err.Error(), "directory") {
		t.Errorf("Convert = %v, want a directory that is not valid", err)
	}
}

type lostReader struct{}

var errLost = fmt.Errorf("connection lost: %w", io.EOF)

func (lostReader) Read([]byte) (int, error) { return 0, errLost }

// TestWrappedEOF checks that only io.EOF itself is the end of the archive.
func TestWrappedEOF(t *testing.T) {
	t.Parallel()

	archive := archiveOf(t, file("a", "x"))
	for _, at := range []int{0, 40, len(archive)} {
		r := io.MultiReader(bytes.NewReader(archive[:at]), lostReader{})

		_, err := fileset.Convert(r, spool(t), io.Discard, producer(), fileset.DefaultLimits())
		if !errors.Is(err, errLost) || errors.Is(err, fileset.ErrArchive) {
			t.Errorf("Convert of %d bytes = %v, want only the cause", at, err)
		}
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

	// The product with the size of a header does not fit in 64 bits.
	many := fileset.DefaultLimits()
	many.Entries = 1 << 50

	if _, _, err = convert(t, archive, many); err != nil {
		t.Errorf("Convert with 1<<50 entries: %v", err)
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

	for _, cause := range []error{syscall.ENOENT, syscall.ENOTDIR, syscall.ELOOP} {
		bad := &fs.PathError{Op: "statat", Path: "secret", Err: cause}
		if err := fileset.CheckedLink(bad); !errors.Is(err, fileset.ErrCorrupt) {
			t.Errorf("CheckedLink(%v) = %v, want ErrCorrupt", bad, err)
		}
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

// TestUnpackModes checks the modes with a strict umask. It runs in its own
// process, because the umask belongs to the process.
func TestUnpackModes(t *testing.T) {
	t.Parallel()

	if !alone(t) {
		return
	}

	syscall.Umask(0o077)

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

// lastReader gives an error one time, with the last bytes, and then io.EOF.
type lastReader struct{ data []byte }

func (r *lastReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}

	n := copy(p, r.data)

	r.data = r.data[n:]
	if len(r.data) == 0 {
		return n, errLost
	}

	return n, nil
}

// TestUnpackErrorWithLastBytes checks that an error that comes with the last
// bytes is not lost.
func TestUnpackErrorWithLastBytes(t *testing.T) {
	t.Parallel()

	set, raw := mustConvert(t, file("a", "x"))
	if err := set.Unpack(&lastReader{data: raw}, openRoot(t)); !errors.Is(err, errLost) {
		t.Errorf("Unpack = %v, want the error of the reader", err)
	}
}

// TestConvertFileOverTarLimit sends the header of a file that a tar header of the
// canonical form cannot hold, with limits that allow the file.
func TestConvertFileOverTarLimit(t *testing.T) {
	t.Parallel()

	var raw bytes.Buffer

	hdr := &tar.Header{Typeflag: tar.TypeReg, Name: "a", Mode: 0o644, Size: 8 << 30, Format: tar.FormatGNU}
	if err := tar.NewWriter(&raw).WriteHeader(hdr); err != nil {
		t.Fatalf("WriteHeader: %v", err)
	}

	l := fileset.DefaultLimits()
	l.File, l.Content = 1<<40, 1<<40

	if _, _, err := convert(t, gzipped(t, raw.Bytes()), l); !errors.Is(err, fileset.ErrLimit) {
		t.Errorf("Convert = %v, want ErrLimit", err)
	}
}

// TestLongestTarget unpacks a link with the longest target that the system
// accepts, and refuses one more byte in Convert and in Read.
func TestLongestTarget(t *testing.T) {
	t.Parallel()

	const longest = 4095

	up := strings.Repeat("../", 15)
	deep := strings.Repeat("d/", 15) + "l"

	name := strings.Repeat(strings.Repeat("n", 250)+"/", 16)
	name += strings.Repeat("n", longest-len(up)-len(name))

	set, raw := mustConvert(t, file(name, "x"), link(deep, up+name))
	if err := set.Unpack(bytes.NewReader(raw), openRoot(t)); err != nil {
		t.Errorf("Unpack of a target with %d bytes: %v", longest, err)
	}

	longer := name + "n"

	_, _, err := convert(t, archiveOf(t, file(longer, "x"), link(deep, up+longer)), fileset.DefaultLimits())
	if !errors.Is(err, fileset.ErrArchive) {
		t.Errorf("Convert of a target with %d bytes = %v, want ErrArchive", longest+1, err)
	}

	manifest := bytes.ReplaceAll(set.Manifest(), []byte(name), []byte(longer))
	if _, err = fileset.Read(manifest, digest(manifest), fileset.DefaultLimits()); !errors.Is(err, fileset.ErrCorrupt) {
		t.Errorf("Read of a target with %d bytes = %v, want ErrCorrupt", longest+1, err)
	}
}
