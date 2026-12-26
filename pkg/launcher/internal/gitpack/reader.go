package gitpack

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"io"
	"math"
)

const (
	// headerBytes is the size of the header: "PACK", the version, the count.
	headerBytes = 12

	magic      = "PACK"
	minVersion = 2
	maxVersion = 3

	bufferBytes = 64 << 10
)

// The bits of the variable-length numbers of the format.
const (
	moreBit   = 0x80
	valueBits = 7
	valueMask = 0x7f

	typeShift     = 4
	typeMask      = 0x07
	firstSizeMask = 0x0f
)

// The header of a zlib stream has 2 bytes. dictionaryBit of the second byte
// says that the stream needs a preset dictionary.
const (
	zlibHeaderBytes = 2
	dictionaryBit   = 0x20
)

// delta is one entry that makes an object from a base.
type delta struct {
	// offset is the start of the compressed instructions in the pack, and size
	// their size after decompression.
	offset int64
	size   int64
}

// reader is the state of one call of Read.
type reader struct {
	pack  *source
	spool io.Writer
	// stored reads the spool.
	stored  io.ReaderAt
	objects map[id]object
	// roots holds each entry that is not a delta, in the order of the pack.
	roots []base
	// byOffset and byID hold the deltas that wait for their base.
	byOffset map[int64][]entry
	byID     map[id][]entry
	format   Format
	limits   Limits
	// end is the end of the last entry and the start of the trailer.
	end int64
	// inflated is the sum that Limits.Inflated bounds.
	inflated int64
	spooled  int64
	count    int
	waiting  int
	inflater inflater
	// packed, delta and made are the buffers of the entry, of the instructions
	// and of the object that a delta makes. A pack can have many small deltas,
	// so each delta uses them again.
	packed *bufio.Reader
	delta  *bufio.Reader
	made   *bufio.Writer
}

// base is an object that a delta can name, by the start of its entry or by its
// ID.
type base struct {
	object

	start int64
	key   id
}

// entry is a delta with the start of its entry, by which another delta can
// name it.
type entry struct {
	start int64
	delta delta
}

// source is the pack or the spool. It keeps the first error
// that is not from the content of the pack, because zlib and bufio report an
// error of the file and a broken stream in the same way.
type source struct {
	r io.ReaderAt
	// stop returns an error when the caller canceled the work.
	stop func() error
	err  error
}

// ReadAt implements io.ReaderAt.
func (s *source) ReadAt(b []byte, off int64) (int, error) {
	if err := s.stop(); err != nil {
		s.err = err

		return 0, fmt.Errorf("read the pack: %w", err)
	}

	n, err := s.r.ReadAt(b, off)
	if err != nil && !errors.Is(err, io.EOF) {
		s.err = err

		return n, fmt.Errorf("read the pack: %w", err)
	}

	return n, readError(err)
}

// readError returns io.EOF as it is, because the packages bufio, io and zlib
// compare it with ==, and wraps another error.
func readError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, io.EOF):
		return io.EOF
	default:
		return fmt.Errorf("read the pack: %w", err)
	}
}

func newReader(ctx context.Context, in Input, spool Spool, l Limits) (*reader, error) {
	if err := in.Format.check(); err != nil {
		return nil, err
	}

	return &reader{
		pack: &source{r: in.Data, stop: ctx.Err, err: nil}, spool: spool, stored: spool,
		objects: map[id]object{}, roots: nil,
		byOffset: map[int64][]entry{}, byID: map[id][]entry{},
		format: in.Format, limits: l, end: in.Size - int64(in.Format.newHash().Size()),
		inflated: 0, spooled: 0, count: 0, waiting: 0, inflater: newInflater(),
		packed: bufio.NewReader(nil), delta: bufio.NewReader(nil), made: bufio.NewWriterSize(nil, bufferBytes),
	}, nil
}

// cause returns the error of the file or of the context behind err, or err.
func (r *reader) cause(err error) error {
	if r.pack.err != nil {
		return fmt.Errorf("read the pack: %w", r.pack.err)
	}

	return err
}

// corrupt returns ErrCorrupt with the place in the pack.
func corrupt(at int64, what string) error {
	return fmt.Errorf("%w: %s, in the entry at byte %d", ErrCorrupt, what, at)
}

// scanner reads the entries in order. The pack hash sees each byte that the
// buffer reads.
type scanner struct {
	buf  *bufio.Reader
	read int64
}

// ReadByte implements io.ByteReader, so that zlib reads no byte after its
// stream.
func (s *scanner) ReadByte() (byte, error) {
	b, err := s.buf.ReadByte()
	if err == nil {
		s.read++
	}

	return b, readError(err)
}

// Read implements io.Reader.
func (s *scanner) Read(b []byte) (int, error) {
	n, err := s.buf.Read(b)
	s.read += int64(n)

	return n, readError(err)
}

// Peek implements peeker.
func (s *scanner) Peek(n int) ([]byte, error) {
	b, err := s.buf.Peek(n)

	return b, readError(err)
}

// entries reads the header, each entry and the trailer.
func (r *reader) entries() error {
	sum := r.format.newHash()
	body := io.TeeReader(io.NewSectionReader(r.pack, 0, r.end), sum)
	s := &scanner{buf: bufio.NewReaderSize(body, bufferBytes), read: 0}

	if err := r.header(s); err != nil {
		return err
	}

	for range r.count {
		if err := r.entry(s); err != nil {
			return err
		}
	}

	if s.read != r.end {
		return fmt.Errorf("%w: it has %d bytes after its last object", ErrCorrupt, r.end-s.read)
	}

	return r.trailer(sum)
}

// header reads the magic, the version and the number of objects.
func (r *reader) header(s *scanner) error {
	var b [headerBytes]byte

	if _, err := io.ReadFull(s, b[:]); err != nil {
		return fmt.Errorf("%w: no header", ErrCorrupt)
	}

	version := binary.BigEndian.Uint32(b[len(magic):])
	count := int64(binary.BigEndian.Uint32(b[len(magic)+4:]))

	switch {
	case !bytes.HasPrefix(b[:], []byte(magic)):
		return fmt.Errorf("%w: it does not start with %q", ErrCorrupt, magic)
	case version < minVersion || version > maxVersion:
		return fmt.Errorf("%w: version %d", ErrCorrupt, version)
	case count > int64(r.limits.Objects):
		return fmt.Errorf("%w: %d objects, and the limit is %d", ErrTooLarge, count, r.limits.Objects)
	}

	r.count = int(count)

	return nil
}

// trailer compares the hash of the body with the last bytes of the pack.
func (r *reader) trailer(sum hash.Hash) error {
	got := make([]byte, sum.Size())
	if _, err := io.ReadFull(io.NewSectionReader(r.pack, r.end, int64(len(got))), got); err != nil {
		return fmt.Errorf("%w: no trailer", ErrCorrupt)
	}

	if !bytes.Equal(got, sum.Sum(nil)) {
		return fmt.Errorf("%w: the trailer is not the hash of the pack", ErrCorrupt)
	}

	return nil
}

// entry reads one entry: an object, or a delta that waits for its base.
func (r *reader) entry(s *scanner) error {
	start := s.read

	typ, size, err := entryHeader(s, start)
	if err != nil {
		return err
	}

	var wait func(entry)

	switch typ {
	case Commit, Tree, Blob, Tag:
	case offsetDelta:
		at, baseErr := baseOffset(s, start)
		if baseErr != nil {
			return baseErr
		}

		wait = func(e entry) { r.byOffset[at] = append(r.byOffset[at], e) }
	case refDelta:
		var key id
		if _, err = io.ReadFull(s, key[:r.format.newHash().Size()]); err != nil {
			return corrupt(start, "no base ID")
		}

		wait = func(e entry) { r.byID[key] = append(r.byID[key], e) }
	default:
		return corrupt(start, typ.String())
	}

	if err := r.grow(size); err != nil {
		return err
	}

	offset := s.read

	if wait != nil {
		wait(entry{start: start, delta: delta{offset: offset, size: size}})
		r.waiting++

		return r.inflater.copy(io.Discard, s, size, start)
	}

	h := newObjectHash(r.format, typ, size)
	if err := r.inflater.copy(h, s, size, start); err != nil {
		return err
	}

	o := object{offset: offset, size: size, spooled: false, typ: typ}
	key := sumID(h)

	r.add(key, o)
	r.roots = append(r.roots, base{object: o, start: start, key: key})

	return nil
}

// add keeps an object whose ID was computed. Two objects with one ID count as
// one, and the first one stays.
func (r *reader) add(key id, o object) {
	if _, ok := r.objects[key]; !ok {
		r.objects[key] = o
	}
}

// grow adds size to the sum of the inflated bytes, before any byte is
// inflated.
func (r *reader) grow(size int64) error {
	if size > r.limits.Inflated-r.inflated {
		return fmt.Errorf("%w: its objects have more than %d bytes", ErrTooLarge, r.limits.Inflated)
	}

	r.inflated += size

	return nil
}

// entryHeader reads the type and the size of an entry.
func entryHeader(s io.ByteReader, start int64) (Type, int64, error) {
	b, err := s.ReadByte()
	if err != nil {
		return 0, 0, corrupt(start, "no entry")
	}

	typ := Type(b >> typeShift & typeMask)
	size := int64(b & firstSizeMask)

	if b&moreBit == 0 {
		return typ, size, nil
	}

	rest, err := number(s, typeShift)
	if err != nil {
		return 0, 0, corrupt(start, "a wrong entry size")
	}

	return typ, size | rest, nil
}

// errNumber reports a number that ends too early or that does not fit.
var errNumber = errors.New("wrong number")

// number reads a number of the form of a size: 7 bits in each byte, the
// lowest bits first. The first byte starts at the bit shift.
func number(s io.ByteReader, shift uint) (int64, error) {
	var n int64

	for {
		b, err := s.ReadByte()
		if err != nil {
			return 0, errNumber
		}

		v := int64(b & valueMask)
		if shift > 62 || v > math.MaxInt64>>shift {
			return 0, errNumber
		}

		n |= v << shift

		if b&moreBit == 0 {
			return n, nil
		}

		shift += valueBits
	}
}

// baseOffset reads the distance of an offset delta and returns the start of the
// entry of its base, which is before the delta.
func baseOffset(s io.ByteReader, start int64) (int64, error) {
	var distance int64

	for first := true; ; first = false {
		b, err := s.ReadByte()
		if err != nil {
			return 0, corrupt(start, "no base offset")
		}

		if !first {
			distance++
		}

		distance = distance<<valueBits | int64(b&valueMask)

		// The check of each byte keeps the shift from an overflow, which could
		// give the start of a valid entry.
		if distance > start-headerBytes {
			return 0, corrupt(start, "a base before the first entry")
		}

		if b&moreBit == 0 {
			break
		}
	}

	// A distance of 0 names the delta itself. It never gets an object, so
	// resolve refuses the pack.
	return start - distance, nil
}

// peeker is a buffered source of a zlib stream.
type peeker interface {
	io.Reader
	io.ByteReader
	// Peek returns the next n bytes and does not read them.
	Peek(n int) ([]byte, error)
}

// checkStream refuses a zlib stream with a preset dictionary. The pack format
// has none, but the package zlib accepts an empty one.
func checkStream(src peeker) error {
	b, err := src.Peek(zlibHeaderBytes)
	if err != nil || b[1]&dictionaryBit != 0 {
		return fmt.Errorf("%w: a broken zlib stream", ErrCorrupt)
	}

	return nil
}

// inflate returns the content of the zlib stream at the start of src.
func inflate(src peeker) (io.Reader, error) {
	if err := checkStream(src); err != nil {
		return nil, err
	}

	z, err := zlib.NewReader(src)
	if err != nil {
		return nil, fmt.Errorf("%w: a broken zlib stream", ErrCorrupt)
	}

	return z, nil
}

// inflater reads many zlib streams with one decompressor and one buffer.
type inflater struct {
	z   io.Reader
	buf []byte
}

func newInflater() inflater {
	return inflater{z: nil, buf: make([]byte, bufferBytes)}
}

// open returns the content of the zlib stream at the start of src. It is valid
// until the next call.
func (i *inflater) open(src peeker) (io.Reader, error) {
	if again, ok := i.z.(zlib.Resetter); ok {
		if err := checkStream(src); err != nil {
			return nil, err
		}

		if err := again.Reset(src, nil); err != nil {
			return nil, fmt.Errorf("%w: a broken zlib stream", ErrCorrupt)
		}

		return i.z, nil
	}

	z, err := inflate(src)
	if err != nil {
		return nil, err
	}

	i.z = z

	return z, nil
}

// copy writes the content of the zlib stream at the start of src to dst. It
// must have exactly size bytes and a correct checksum.
func (i *inflater) copy(dst io.Writer, src peeker, size, start int64) error {
	z, err := i.open(src)
	if err != nil {
		return corrupt(start, "a broken zlib stream")
	}

	// One byte more than the size makes zlib read its checksum, and shows an
	// entry that is longer than its header says.
	n, err := io.CopyBuffer(dst, io.LimitReader(z, size+1), i.buf)
	if err != nil {
		return corrupt(start, "a broken zlib stream")
	}

	if n != size {
		return corrupt(start, "another size than its header says")
	}

	return nil
}
