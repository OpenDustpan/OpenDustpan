// Package gitpack reads a Git pack from an untrusted source with the standard
// library only. Read checks the complete pack one time: the format, the size of
// each object, each delta, and the trailer. It computes the ID of each object
// from its content. A Pack gives an object only by that ID, so a caller never
// gets content that does not match the ID that it asked for.
//
// The format is the one of the Git document gitformat-pack.
package gitpack

import (
	"bufio"
	"context"
	"crypto/sha1" //nolint:gosec // The object format SHA-1 of Git names its objects with it.
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"strconv"
)

var (
	// ErrCorrupt reports a pack that breaks the format, or an object that the
	// pack does not hold with the ID and the type of the call.
	ErrCorrupt = errors.New("the git pack is corrupt")
	// ErrTooLarge reports a pack above a limit.
	ErrTooLarge = errors.New("the git pack is too large")
	// ErrFormat reports a Format that this package does not know.
	ErrFormat = errors.New("unknown git object format")
)

// Format is the object format of a repository: the hash that makes the IDs.
type Format string

// Object formats.
const (
	SHA1   Format = "sha1"
	SHA256 Format = "sha256"
)

// newHash returns the hash of f, or nil for an unknown format.
func (f Format) newHash() hash.Hash {
	switch f {
	case SHA1:
		// Git names the objects of such a repository with SHA-1. The launcher also
		// checks the SHA-256 of the complete pack.
		// nosemgrep: go.lang.security.audit.crypto.use_of_weak_crypto.use-of-sha1.use-of-sha1
		return sha1.New() //nolint:gosec // The object format SHA-1 of Git names its objects with it.
	case SHA256:
		return sha256.New()
	default:
		return nil
	}
}

// Type is the type of an object.
type Type uint8

// Object types, with the numbers of the pack format.
const (
	Commit Type = 1
	Tree   Type = 2
	Blob   Type = 3
	Tag    Type = 4
)

// The entry types of a delta, with the numbers of the pack format.
const (
	offsetDelta Type = 6
	refDelta    Type = 7
)

// String returns the name that Git uses in the header of an object.
func (t Type) String() string {
	switch t {
	case Commit:
		return "commit"
	case Tree:
		return "tree"
	case Blob:
		return "blob"
	case Tag:
		return "tag"
	case offsetDelta:
		return "offset delta"
	case refDelta:
		return "reference delta"
	default:
		return "type " + strconv.Itoa(int(t))
	}
}

// Limits bounds the work and the memory of Read. A pack above a limit gives
// ErrTooLarge. A limit of 0 allows nothing.
type Limits struct {
	// Objects is the number of objects of the pack.
	Objects int
	// Inflated is the sum of the sizes of all entries after decompression and
	// of all objects that a delta makes, in bytes. It bounds the spool too.
	Inflated int64
	// Delta is the size of the largest object that takes part in a delta, in
	// bytes. Read holds one such object in memory at a time.
	Delta int64
}

// Spool holds the objects that a delta makes. An *os.File implements it. Read
// writes to it from its start, so it must be empty. The caller keeps it as long
// as it uses the Pack, and then removes it.
type Spool interface {
	io.Writer
	io.ReaderAt
}

// id is an object ID. An ID of SHA-1 uses the first 20 bytes.
type id [sha256.Size]byte

// object is one object whose ID was computed from its content.
type object struct {
	// offset is the start of the compressed content in the pack, or the start
	// of the content in the spool.
	offset  int64
	size    int64
	spooled bool
	typ     Type
}

// Pack is a pack that passed every check. Only Read makes one.
type Pack struct {
	pack    io.ReaderAt
	spool   io.ReaderAt
	objects map[id]object
	// end is the end of the last entry, before the trailer.
	end    int64
	format Format
}

// Input is a pack that nothing checked yet.
type Input struct {
	Data   io.ReaderAt
	Size   int64
	Format Format
}

// Read checks the pack in and returns its objects. It returns ErrFormat,
// ErrCorrupt, ErrTooLarge, the error of the context, or an error of in.Data or
// of spool. A delta must have its base in the pack. The limits do not bound the
// time that a stream of empty blocks takes, which grows with the size of the
// pack, so ctx needs a deadline.
func Read(ctx context.Context, in Input, spool Spool, l Limits) (*Pack, error) {
	r, err := newReader(ctx, in, spool, l)
	if err != nil {
		return nil, err
	}

	if err = r.entries(); err != nil {
		return nil, r.cause(err)
	}

	if err = r.resolve(); err != nil {
		return nil, r.cause(err)
	}

	return &Pack{pack: in.Data, spool: spool, objects: r.objects, end: r.end, format: in.Format}, nil
}

// Size returns the size of the object with the hex ID name, in bytes. It returns
// ErrCorrupt when the pack has no object with the ID and the type t.
func (p *Pack) Size(name string, t Type) (int64, error) {
	_, o, err := p.find(name, t)

	return o.size, err
}

// Open returns the content of the object with the hex ID name. It returns
// ErrCorrupt as Size. The reader computes the ID again: when the pack or the
// spool changed after Read, the read of the last byte gives ErrCorrupt. An error
// of the pack or the spool file stays in the chain of the error. Open and the
// reader have no context: a stream of empty blocks can take minutes, so Input.Data
// must fail when the work of the caller must stop.
func (p *Pack) Open(name string, t Type) (io.ReadCloser, error) {
	want, o, err := p.find(name, t)
	if err != nil {
		return nil, err
	}

	c := &content{
		src: nil, file: &source{r: p.pack, stop: func() error { return nil }, err: nil},
		sum: newObjectHash(p.format, o.typ, o.size), left: o.size, want: want, err: nil,
	}

	if o.spooled {
		c.file.r = p.spool
		c.src = io.NewSectionReader(c.file, o.offset, o.size)

		return c, nil
	}

	// Defense in depth: the section ends before the trailer, but the size and the
	// ID of the object already refuse content from there.
	c.src, err = inflate(bufio.NewReader(io.NewSectionReader(c.file, o.offset, p.end-o.offset)))
	if err != nil {
		return nil, c.cause()
	}

	return c, nil
}

// find returns the object with the hex ID name and the type t.
func (p *Pack) find(name string, t Type) (id, object, error) {
	key, err := parseID(p.format, name)
	if err != nil {
		return id{}, object{}, err
	}

	o, ok := p.objects[key]
	if !ok {
		return id{}, object{}, fmt.Errorf("%w: it has no object %s", ErrCorrupt, name)
	}

	if o.typ != t {
		return id{}, object{}, fmt.Errorf("%w: object %s is a %s and not a %s", ErrCorrupt, name, o.typ, t)
	}

	return key, o, nil
}

// parseID returns the ID with the hex form name. The error does not hold name,
// because it can come from an untrusted source.
func parseID(f Format, name string) (id, error) {
	var key id

	h := f.newHash()
	if h == nil {
		return key, ErrFormat
	}

	if len(name) != hex.EncodedLen(h.Size()) {
		return key, fmt.Errorf("%w: an object ID of %s has %d characters", ErrCorrupt, f, hex.EncodedLen(h.Size()))
	}

	n, err := hex.Decode(key[:], []byte(name))
	if err != nil || hex.EncodeToString(key[:n]) != name {
		return id{}, fmt.Errorf("%w: an object ID is not lowercase hex", ErrCorrupt)
	}

	return key, nil
}

// newObjectHash returns the hash of an object after its header.
func newObjectHash(f Format, t Type, size int64) hash.Hash {
	h := f.newHash()
	// A hash never returns an error.
	h.Write([]byte(t.String() + " " + strconv.FormatInt(size, 10) + "\x00"))

	return h
}

// sumID returns the ID that h computed.
func sumID(h hash.Hash) id {
	var key id

	copy(key[:], h.Sum(nil))

	return key
}

// content reads one object and checks its size and its ID at the end.
type content struct {
	src  io.Reader
	file *source
	sum  hash.Hash
	left int64
	want id
	// err is the result of each later read.
	err error
}

// Read implements io.Reader. The read that gives the last byte checks the
// object, so a caller that reads exactly Size bytes gets the check too.
//
// Defense in depth: the function Read checked each object before. This check
// stays so that a pack or a spool that another process changes after that
// check never gives other content in silence.
func (c *content) Read(b []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}

	n, err := c.src.Read(b)
	_, _ = c.sum.Write(b[:n])
	c.left -= int64(n)

	if err != nil && (c.left > 0 || !errors.Is(err, io.EOF)) {
		// The hash has the n bytes and the caller does not, so a later read must
		// not go on.
		c.err = c.cause()

		return 0, c.err
	}

	if c.left > 0 {
		return n, nil
	}

	if c.err = c.finish(); !errors.Is(c.err, io.EOF) {
		return 0, c.err
	}

	return n, io.EOF
}

// Close implements io.Closer. The caller owns the pack and the spool, so there
// is nothing to close.
func (c *content) Close() error {
	c.err = fs.ErrClosed

	return nil
}

// finish returns io.EOF when the source has no more bytes and the object has
// its ID.
func (c *content) finish() error {
	var more [1]byte

	if _, err := io.ReadFull(c.src, more[:]); !errors.Is(err, io.EOF) || sumID(c.sum) != c.want {
		return c.cause()
	}

	return io.EOF
}

// cause returns the error of the file, or ErrCorrupt when the file had none.
func (c *content) cause() error {
	if c.file.err != nil {
		return fmt.Errorf("read an object of the pack: %w", c.file.err)
	}

	return fmt.Errorf("%w: an object changed after the check", ErrCorrupt)
}
