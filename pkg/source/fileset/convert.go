package fileset

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// maxRecordPadding is the zero padding that a tar program can put at the end
// of an archive.
const maxRecordPadding = 10_240

var errOver = errors.New("above the limit")

// Spool holds the content of the files while Convert sorts them. An *os.File
// implements it. Convert writes to it from its start, so it must be empty.
type Spool interface {
	io.Writer
	io.ReaderAt
}

// Convert reads the gzip tar archive r one time and writes the canonical tar
// file of its files and links to w. It drops the directory entries, the owners
// and the times. It refuses every other type of entry, and never repairs a
// path or a target.
//
// It returns ErrArchive for an archive that breaks a rule, ErrLimit for a
// limit, or an error of r, spool or w. After an error, the bytes in w are not
// a file set. The limits do not bound the size of r, so the caller does.
func Convert(r io.Reader, spool Spool, w io.Writer, p Producer, l Limits) (*Set, error) {
	if !p.valid() {
		return nil, fmt.Errorf("%w: the producer is not valid", ErrArchive)
	}

	a := &archive{
		src:   &source{r: r, err: nil},
		plain: &capped{r: nil, left: l.tar() + maxRecordPadding, over: false},
		spool: &sink{w: spool, err: nil}, limits: l,
		items: nil, dirs: nil, offset: 0, count: 0,
	}
	if err := a.read(); err != nil {
		return nil, err
	}

	slices.SortStableFunc(a.items, func(x, y item) int { return strings.Compare(x.Path, y.Path) })

	t, err := newTree(ErrArchive, a.items, l)
	if err != nil {
		return nil, err
	}

	// After newTree, so that no link names an empty directory: a file set does
	// not have it.
	dirs := t.sortedDirs()
	if derr := t.addDeclared(a.dirs); derr != nil {
		return nil, derr
	}

	ref, err := writeTar(w, spool, a.items)
	if err != nil {
		return nil, err
	}

	entries := entriesOf(a.items)

	raw, err := encode(p, entries, ref)
	if err != nil {
		return nil, err
	}

	if int64(len(raw)) > l.Manifest {
		return nil, fmt.Errorf("%w: the manifest has more than %d bytes", ErrLimit, l.Manifest)
	}

	return &Set{digest: digestOf(raw), manifest: raw, entries: entries, dirs: dirs, tar: ref}, nil
}

// addDeclared checks the directory entries of an archive against the tree.
func (t *tree) addDeclared(dirs []item) error {
	seen := make(map[string]struct{}, len(dirs))

	for _, d := range dirs {
		_, again := seen[d.Path]
		_, taken := t.modes[d.Path]

		if again || taken {
			return refuse(ErrArchive, d.number, "has the path of another entry")
		}

		seen[d.Path] = struct{}{}

		if err := t.addParents(ErrArchive, d.Path, d.number); err != nil {
			return err
		}

		t.dirs[d.Path] = struct{}{}
	}

	if len(t.modes)+len(t.dirs) > t.limits.Entries {
		return tooManyEntries(t.limits)
	}

	return nil
}

func writeTar(w io.Writer, spool io.ReaderAt, items []item) (blobRef, error) {
	h := sha256.New()
	out := io.MultiWriter(w, h)

	for _, it := range items {
		if _, err := out.Write(header(it.entry)); err != nil {
			return blobRef{}, fmt.Errorf("write the tar file: %w", err)
		}

		if _, err := io.CopyN(out, io.NewSectionReader(spool, it.offset, it.Size), it.Size); err != nil {
			return blobRef{}, fmt.Errorf("write the tar file: %w", err)
		}

		if _, err := out.Write(make([]byte, padding(it.Size))); err != nil {
			return blobRef{}, fmt.Errorf("write the tar file: %w", err)
		}
	}

	if _, err := out.Write(make([]byte, endSize)); err != nil {
		return blobRef{}, fmt.Errorf("write the tar file: %w", err)
	}

	return blobRef{SHA256: hex.EncodeToString(h.Sum(nil)), Size: tarSize(entriesOf(items))}, nil
}

// archive reads the archive of a client.
type archive struct {
	src    *source
	plain  *capped
	spool  *sink
	items  []item
	dirs   []item
	limits Limits
	offset int64
	// count is the number of entries of every type.
	count int
}

func (a *archive) read() error {
	// The gzip reader takes no byte after the stream from a bufio.Reader.
	in := bufio.NewReader(a.src)

	gz, err := gzip.NewReader(in)
	if err != nil {
		return a.failed(err)
	}

	gz.Multistream(false)
	a.plain.r = gz

	tr := tar.NewReader(a.plain)

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return a.failed(err)
		}

		if err := a.add(hdr, tr); err != nil {
			return err
		}
	}

	return a.end(in)
}

// end checks that nothing but zero bytes follows the last entry, and that
// nothing follows the gzip stream. It also makes the gzip reader check its sum.
func (a *archive) end(in io.ByteReader) error {
	buf := make([]byte, blockSize)

	for {
		n, err := a.plain.Read(buf)
		if slices.ContainsFunc(buf[:n], func(b byte) bool { return b != 0 }) {
			return fmt.Errorf("%w: data after the last entry", ErrArchive)
		}

		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return a.failed(err)
		}
	}

	switch _, err := in.ReadByte(); {
	case err == nil:
		return fmt.Errorf("%w: data after the gzip stream", ErrArchive)
	case errors.Is(err, io.EOF):
		return nil
	default:
		return a.failed(err)
	}
}

func (a *archive) add(hdr *tar.Header, content io.Reader) error {
	a.count++
	if a.count > a.limits.Entries {
		return tooManyEntries(a.limits)
	}

	for key := range hdr.PAXRecords {
		if !knownRecord(key) {
			return refuse(ErrArchive, a.count, "has an extended header that is not allowed")
		}
	}

	it := item{
		Path: hdr.Name, Mode: modeFile, Size: hdr.Size, SHA256: "", Target: "", number: a.count, offset: a.offset,
	}

	switch hdr.Typeflag {
	case tar.TypeReg:
		return a.addFile(it, hdr.Mode, content)
	case tar.TypeSymlink:
		it.Mode, it.Target = modeSymlink, hdr.Linkname
		a.items = append(a.items, it)
	case tar.TypeDir:
		it.Path = strings.TrimSuffix(it.Path, "/")
		if !validPath(it.Path) || it.Size != 0 {
			return refuse(ErrArchive, it.number, "is a directory that is not valid")
		}

		a.dirs = append(a.dirs, it)
	default:
		return refuse(ErrArchive, it.number, "is not a file, a directory or a symbolic link")
	}

	return nil
}

func (a *archive) addFile(it item, mode int64, content io.Reader) error {
	const ownerExecute = 0o100
	if mode&ownerExecute != 0 {
		it.Mode = modeExecutable
	}

	// Defense in depth: newTree checks the two limits too. These checks stay,
	// because they stop a large file before it fills the spool.
	if it.Size > a.limits.File {
		return tooLargeFile(it.number, a.limits)
	}

	if a.offset+it.Size > a.limits.Content {
		return fmt.Errorf("%w: the files have more than %d bytes", ErrLimit, a.limits.Content)
	}

	h := sha256.New()
	if _, err := io.CopyN(io.MultiWriter(a.spool, h), content, it.Size); err != nil {
		return a.failed(err)
	}

	it.SHA256 = hex.EncodeToString(h.Sum(nil))
	a.offset += it.Size
	a.items = append(a.items, it)

	return nil
}

// failed gives the cause of an error of the tar or the gzip reader.
func (a *archive) failed(err error) error {
	switch {
	case a.src.err != nil:
		return fmt.Errorf("read the archive: %w", a.src.err)
	case a.spool.err != nil:
		return fmt.Errorf("write the spool: %w", a.spool.err)
	case a.plain.over:
		return fmt.Errorf("%w: the archive has more than %d bytes", ErrLimit, a.limits.tar()+maxRecordPadding)
	default:
		return fmt.Errorf("%w: %w", ErrArchive, err)
	}
}

// knownRecord reports whether an archive may have the PAX record key. The
// records of a sparse file are not in the list, because its size is not the
// size of its data.
func knownRecord(key string) bool {
	switch key {
	case "path", "linkpath", "size", "uid", "gid", "uname", "gname", "mtime", "atime", "ctime":
		return true
	default:
		return false
	}
}

// capped fails when its reader gives more than left bytes.
type capped struct {
	r    io.Reader
	left int64
	over bool
}

func (c *capped) Read(p []byte) (int, error) {
	// One byte above the limit shows that the reader has more.
	if int64(len(p)) > c.left+1 {
		p = p[:c.left+1]
	}

	n, err := c.r.Read(p)
	if int64(n) > c.left {
		c.over = true

		return 0, errOver
	}

	c.left -= int64(n)

	return n, err //nolint:wrapcheck // A reader passes io.EOF on as it is.
}

// sink remembers the error of its writer.
type sink struct {
	w   io.Writer
	err error
}

func (s *sink) Write(p []byte) (int, error) {
	n, err := s.w.Write(p)
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}

	s.err = err

	return n, err
}
