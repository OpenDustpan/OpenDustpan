package release

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
)

// The kinds of refusal of Verify. The message of a refusal starts with the
// text of its kind.
var (
	ErrMissingFile    = errors.New("missing file")
	ErrUnexpectedFile = errors.New("unexpected file")
	ErrSumsEntry      = errors.New("SHA256SUMS has an unexpected entry")
	ErrSumsNoEntry    = errors.New("SHA256SUMS has no entry")
	ErrChecksum       = errors.New("checksum mismatch")
	ErrArchiveContent = errors.New("archive content")
	ErrStamp          = errors.New("stamp mismatch")
)

// Limits are the bounds of the inputs that Verify reads. A set that is
// larger is refused.
type Limits struct {
	Sums     int64 // the size of SHA256SUMS
	Archive  int64 // the size of one archive file
	Unpacked int64 // the size of the tar stream of one archive
	Entries  int   // the number of entries of one archive
}

// The bounds of DefaultLimits. A real set is far smaller: the binary is about
// 72 MiB and an archive holds some hundred entries.
const (
	defaultSumsLimit     = 16 << 10
	defaultArchiveLimit  = 512 << 20
	defaultUnpackedLimit = 1 << 30
	defaultEntriesLimit  = 20000
)

// DefaultLimits returns the bounds of Verify.
func DefaultLimits() Limits {
	return Limits{
		Sums:     defaultSumsLimit,
		Archive:  defaultArchiveLimit,
		Unpacked: defaultUnpackedLimit,
		Entries:  defaultEntriesLimit,
	}
}

// maxEntryNameSize bounds the name of one archive entry.
const maxEntryNameSize = 4096

// sumsLine is the allowlist of one line of SHA256SUMS.
var sumsLine = regexp.MustCompile(`^([0-9a-f]{64}) {2}([^\s/]+)$`)

// entryName is the allowlist of the name of an archive entry.
var entryName = regexp.MustCompile(`^[A-Za-z0-9._+@~=!-]+(/[A-Za-z0-9._+@~=!-]+)*$`)

// Verify checks the set of release archives of version in dir with
// DefaultLimits. It reads dir and changes nothing. It returns the first error
// that it finds:
//
//   - ErrBadVersion: the version is not vMAJOR.MINOR.PATCH;
//   - ErrMissingFile, ErrUnexpectedFile: an archive or SHA256SUMS is absent
//     or is not a regular file, or the directory holds another file;
//   - ErrSumsEntry, ErrSumsNoEntry: SHA256SUMS lacks the line of an archive,
//     or holds another line;
//   - ErrChecksum: the SHA-256 of an archive differs from its line;
//   - ErrArchiveContent: an archive is not a gzip tar file, is larger than a
//     bound, or holds an entry outside the allowlist of the binary, LICENSE,
//     README.md and third_party_licenses/, an entry that is not a file or a
//     directory, a repeated name, a name with an absolute path or a dot part,
//     or lacks LICENSE or a file in third_party_licenses/;
//   - ErrStamp: the binary does not carry the version as its stamp.
//
// Verify never runs the binary and never extracts a file to disk. It reads
// the stamp from the bytes of the binary, so that it can check the binary of
// a platform that is not the platform of the host.
func Verify(version, dir string) error {
	return VerifyWithin(version, dir, DefaultLimits())
}

// VerifyWithin is Verify with the bounds lim.
func VerifyWithin(version, dir string, lim Limits) error {
	// Allowlist of the version. Defense in depth: the command line checks the
	// version too; this check stays so that Verify never uses a value that it
	// did not check, in a file name or in the stamp pattern.
	if err := CheckVersion(version); err != nil {
		return err
	}

	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("%w: the set directory is not a directory", ErrMissingFile)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("%w: the set directory cannot be read", ErrMissingFile)
	}
	defer root.Close() //nolint:errcheck // A directory opened for reading: a close error loses no data.

	archives := ArchiveNames(version)

	files, err := openSet(root, append([]string{SumsName}, archives...))
	if err != nil {
		return err
	}
	defer closeFiles(files)

	sums, err := readSums(files[SumsName], archives, lim.Sums)
	if err != nil {
		return err
	}

	for _, name := range archives {
		if err := checkSum(files[name], name, sums[name], lim.Archive); err != nil {
			return err
		}
	}

	for _, name := range archives {
		if err := checkArchive(files[name], name, version, lim); err != nil {
			return err
		}
	}

	return nil
}

// closeFiles closes the files of a set.
func closeFiles(files map[string]*os.File) {
	for _, f := range files {
		f.Close() //nolint:errcheck,gosec // A file opened for reading: a close error loses no data.
	}
}

// openSet opens each file of the set: first it refuses a missing file, then
// a file that the set does not name.
func openSet(root *os.Root, expected []string) (map[string]*os.File, error) {
	files := map[string]*os.File{}

	for _, name := range expected {
		f, err := openRegular(root, name)
		if err != nil {
			closeFiles(files)

			return nil, err
		}

		files[name] = f
	}

	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		closeFiles(files)

		return nil, fmt.Errorf("%w: the set directory cannot be read", ErrMissingFile)
	}

	for _, e := range entries {
		if _, ok := files[e.Name()]; !ok {
			closeFiles(files)

			return nil, fmt.Errorf("%w: %s", ErrUnexpectedFile, shown(e.Name()))
		}
	}

	return files, nil
}

// openRegular opens the file name of root. It refuses a link and every other
// entry that is not a regular file.
func openRegular(root *os.Root, name string) (*os.File, error) {
	before, err := root.Lstat(name)
	if err != nil || !before.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s", ErrMissingFile, name)
	}

	f, err := root.Open(name)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrMissingFile, name)
	}

	// Defense in depth: Lstat saw a regular file; this check stays so that a
	// file that was replaced by a link or another file after the Lstat is
	// refused. It does not rely on the Lstat.
	after, err := f.Stat()
	if err != nil || !after.Mode().IsRegular() || !os.SameFile(before, after) {
		f.Close() //nolint:errcheck,gosec // A file opened for reading: a close error loses no data.

		return nil, fmt.Errorf("%w: %s", ErrMissingFile, name)
	}

	return f, nil
}

// readSums reads SHA256SUMS: one line "<64 hex>  <name>" for each archive,
// and no other line. It returns the checksum of each archive.
func readSums(f *os.File, archives []string, limit int64) (map[string]string, error) {
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%w: SHA256SUMS cannot be read", ErrSumsEntry)
	}

	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("%w: SHA256SUMS is larger than %d bytes", ErrSumsEntry, limit)
	}

	sums := map[string]string{}

	// An empty file has no line. A file of one newline has one empty line,
	// which the allowlist refuses.
	if len(raw) > 0 {
		for line := range strings.SplitSeq(strings.TrimSuffix(string(raw), "\n"), "\n") {
			if err := addSumsLine(sums, line, archives); err != nil {
				return nil, err
			}
		}
	}

	for _, name := range archives {
		if _, ok := sums[name]; !ok {
			return nil, fmt.Errorf("%w for %s", ErrSumsNoEntry, name)
		}
	}

	return sums, nil
}

// addSumsLine checks one line of SHA256SUMS and adds it to sums.
func addSumsLine(sums map[string]string, line string, archives []string) error {
	m := sumsLine.FindStringSubmatch(line)
	if m == nil {
		return fmt.Errorf("%w: line is not '<sha256>  <name>'", ErrSumsEntry)
	}

	name := m[2]
	if !slices.Contains(archives, name) {
		return fmt.Errorf("%w: %s", ErrSumsEntry, shown(name))
	}

	if _, ok := sums[name]; ok {
		return fmt.Errorf("%w: %s twice", ErrSumsEntry, name)
	}

	sums[name] = m[1]

	return nil
}

// checkSum compares the SHA-256 of the archive with its line.
func checkSum(f *os.File, name, want string, limit int64) error {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("%w: %s cannot be read", ErrChecksum, name)
	}

	h := sha256.New()

	n, err := io.Copy(h, io.LimitReader(f, limit+1))
	if err != nil {
		return fmt.Errorf("%w: %s cannot be read", ErrChecksum, name)
	}

	if n > limit {
		return fmt.Errorf("%w: %s is larger than %d bytes", ErrArchiveContent, name, limit)
	}

	if hex.EncodeToString(h.Sum(nil)) != want {
		return fmt.Errorf("%w: %s", ErrChecksum, name)
	}

	return nil
}

// entryState is what checkArchive found in one archive.
type entryState struct {
	seen          map[string]bool
	hasBinary     bool
	hasLicense    bool
	hasThirdParty bool
	stamp         bool
}

// archiveReader reads the entries of one archive within its bounds.
type archiveReader struct {
	name     string
	lim      Limits
	unpacked *boundedReader
	tr       *tar.Reader
}

// checkArchive reads the archive from the start and checks each entry and
// the stamp of the binary.
func checkArchive(f *os.File, name, version string, lim Limits) error {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("%w: %s cannot be read", ErrArchiveContent, name)
	}

	zr, err := gzip.NewReader(io.LimitReader(f, lim.Archive))
	if err != nil {
		return fmt.Errorf("%w: %s is not a gzip file", ErrArchiveContent, name)
	}

	unpacked := &boundedReader{r: zr, left: lim.Unpacked, over: false}
	ar := archiveReader{name: name, lim: lim, unpacked: unpacked, tr: tar.NewReader(unpacked)}

	state, err := ar.readEntries(version)
	if err != nil {
		return err
	}

	// The rest of the gzip stream: a file with bytes after the tar end, or a
	// damaged gzip trailer, is refused.
	if _, err := io.Copy(io.Discard, unpacked); err != nil {
		return ar.readError(err)
	}

	return finishArchive(state, name, version)
}

// readEntries checks each entry and reads the stamp of the binary.
func (ar archiveReader) readEntries(version string) (entryState, error) {
	state := entryState{
		seen:          map[string]bool{},
		hasBinary:     false,
		hasLicense:    false,
		hasThirdParty: false,
		stamp:         false,
	}

	for count := 0; ; count++ {
		hdr, err := ar.tr.Next()
		if errors.Is(err, io.EOF) {
			return state, nil
		}

		if err != nil {
			return state, ar.readError(err)
		}

		if count >= ar.lim.Entries {
			return state, fmt.Errorf("%w: %s holds more than %d entries", ErrArchiveContent, ar.name, ar.lim.Entries)
		}

		if err := checkEntry(&state, hdr, ar.name); err != nil {
			return state, err
		}

		if hdr.Name == BinaryName {
			found, readErr := hasStamp(ar.tr, version)
			if readErr != nil {
				return state, ar.readError(readErr)
			}

			state.stamp = found
		}
	}
}

// readError returns the refusal of an archive that cannot be read.
func (ar archiveReader) readError(err error) error {
	switch {
	case ar.unpacked.over:
		return fmt.Errorf("%w: %s unpacks to more than %d bytes", ErrArchiveContent, ar.name, ar.lim.Unpacked)
	case errors.Is(err, gzip.ErrChecksum), errors.Is(err, gzip.ErrHeader):
		return fmt.Errorf("%w: %s is not a gzip file", ErrArchiveContent, ar.name)
	default:
		return fmt.Errorf("%w: %s is not a tar file", ErrArchiveContent, ar.name)
	}
}

// checkEntry checks the name and the kind of one entry.
func checkEntry(state *entryState, hdr *tar.Header, archive string) error {
	if hdr.Typeflag != tar.TypeDir && hdr.Typeflag != tar.TypeReg {
		return fmt.Errorf("%w: %s holds %s, which is not a file or a directory",
			ErrArchiveContent, archive, shown(hdr.Name))
	}

	if hdr.Linkname != "" {
		return fmt.Errorf("%w: %s holds %s, which is a link", ErrArchiveContent, archive, shown(hdr.Name))
	}

	name := hdr.Name
	if hdr.Typeflag == tar.TypeDir {
		name = strings.TrimSuffix(name, "/")
	}

	if len(name) > maxEntryNameSize || !entryName.MatchString(name) {
		return fmt.Errorf("%w: %s holds the name %s, which is not allowed",
			ErrArchiveContent, archive, shown(hdr.Name))
	}

	// Defense in depth: the name allowlist refuses a leading slash too; this
	// check stays so that a change of the allowlist cannot let an absolute
	// path pass.
	if strings.HasPrefix(name, "/") {
		return fmt.Errorf("%w: %s holds the absolute path %s", ErrArchiveContent, archive, shown(hdr.Name))
	}

	// Defense in depth: the same reason; the allowlist lets a dot part pass.
	for part := range strings.SplitSeq(name, "/") {
		if part == "." || part == ".." {
			return fmt.Errorf("%w: %s holds the path %s, which has a dot part",
				ErrArchiveContent, archive, shown(hdr.Name))
		}
	}

	if state.seen[name] {
		return fmt.Errorf("%w: %s holds %s twice", ErrArchiveContent, archive, name)
	}

	state.seen[name] = true

	return checkAllowed(state, name, hdr.Typeflag, archive)
}

// checkAllowed checks one entry of the kind typeflag against the allowlist
// of the archive.
func checkAllowed(state *entryState, name string, typeflag byte, archive string) error {
	switch {
	case name == BinaryName || name == licenseName || name == readmeName:
		if typeflag != tar.TypeReg {
			return fmt.Errorf("%w: %s holds a directory named %s", ErrArchiveContent, archive, name)
		}

		state.hasBinary = state.hasBinary || name == BinaryName
		state.hasLicense = state.hasLicense || name == licenseName
	case name == thirdPartyName:
		if typeflag != tar.TypeDir {
			return fmt.Errorf("%w: %s holds a file named %s", ErrArchiveContent, archive, name)
		}
	case strings.HasPrefix(name, thirdPartyName+"/"):
		state.hasThirdParty = state.hasThirdParty || typeflag == tar.TypeReg
	default:
		return fmt.Errorf("%w: %s holds %s, which is not on the list of allowed files",
			ErrArchiveContent, archive, name)
	}

	return nil
}

// finishArchive checks what the archive must hold.
func finishArchive(state entryState, name, version string) error {
	switch {
	case len(state.seen) == 0:
		return fmt.Errorf("%w: %s is empty", ErrArchiveContent, name)
	case !state.hasBinary:
		return fmt.Errorf("%w: %s has no opendustpan binary", ErrArchiveContent, name)
	case !state.hasLicense:
		return fmt.Errorf("%w: %s has no LICENSE", ErrArchiveContent, name)
	case !state.hasThirdParty:
		return fmt.Errorf("%w: %s has no file in third_party_licenses", ErrArchiveContent, name)
	case !state.stamp:
		return fmt.Errorf("%w: %s does not carry the version %s", ErrStamp, name, version)
	}

	return nil
}

// boundedReader returns errTooLarge when its input holds more than left
// bytes.
type boundedReader struct {
	r    io.Reader
	left int64
	over bool
}

var errTooLarge = errors.New("the input is too large")

func (b *boundedReader) Read(p []byte) (int, error) {
	if b.left <= 0 {
		// At the bound, one more byte tells the end of the input from an
		// input that is too large.
		var one [1]byte

		n, err := b.r.Read(one[:])
		if n == 0 && err != nil {
			return 0, err //nolint:wrapcheck // The error of the inner reader, io.EOF included, goes back as it is.
		}

		b.over = true

		return 0, errTooLarge
	}

	if int64(len(p)) > b.left {
		p = p[:b.left]
	}

	n, err := b.r.Read(p)
	b.left -= int64(n)

	return n, err //nolint:wrapcheck // The error of the inner reader, io.EOF included, goes back as it is.
}

// hasStamp reports whether the bytes of r hold the version as a stamp: the
// linker stores the value of -X main.version as a string in the binary. A
// match is the version, not followed by a digit or by a dot and a digit, so
// v0.1.0 does not match v0.1.00 or v0.1.0.1.
func hasStamp(r io.Reader, version string) (bool, error) {
	m := stampMatcher{pattern: []byte(version), buf: nil, found: false, eof: false}

	if _, err := io.Copy(&m, r); err != nil {
		return false, err //nolint:wrapcheck // The caller names the archive.
	}

	m.eof = true
	m.scan()

	return m.found, nil
}

// stampLookahead is the number of bytes after a copy of the version that
// decide whether the copy is the stamp.
const stampLookahead = 2

// stampMatcher finds the stamp in a stream of bytes. It keeps the bytes at
// the end of each write that a match can still need.
type stampMatcher struct {
	pattern []byte
	buf     []byte
	found   bool
	eof     bool // true at the end of the stream
}

func (m *stampMatcher) Write(p []byte) (int, error) {
	if m.found {
		return len(p), nil
	}

	m.buf = append(m.buf, p...)
	m.scan()

	// A match that is not decided starts in the last len(pattern)+1 bytes.
	if keep := len(m.pattern) + stampLookahead - 1; len(m.buf) > keep {
		m.buf = append(m.buf[:0], m.buf[len(m.buf)-keep:]...)
	}

	return len(p), nil
}

// scan looks for a match in buf.
func (m *stampMatcher) scan() {
	from := 0

	for !m.found {
		i := bytes.Index(m.buf[from:], m.pattern)
		if i < 0 {
			return
		}

		at := from + i
		rest := m.buf[at+len(m.pattern):]
		m.found = m.stampEnds(rest[:min(stampLookahead, len(rest))])
		from = at + 1
	}
}

// stampEnds reports whether the bytes after a copy of the version end the
// stamp. The version must not go on with a digit, or with a dot and a digit.
// A line end or the end of the stream ends the stamp. When the bytes cannot
// decide yet, it reports false; the next scan decides with more bytes.
func (m *stampMatcher) stampEnds(next []byte) bool {
	if len(next) == 0 {
		return m.eof
	}

	switch c := next[0]; {
	case c == '\n':
		return true
	case isDigit(c):
		return false
	case c != '.':
		return true
	}

	if len(next) < stampLookahead {
		return m.eof
	}

	return !isDigit(next[1])
}

func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}
