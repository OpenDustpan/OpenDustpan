package gitpack_test

import (
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/internal/gitpack"
)

const (
	entryOffset gitpack.Type = 6
	entryRef    gitpack.Type = 7
)

// builder makes a pack in the format SHA-256 entry by entry, also a pack that Git
// would never make.
type builder struct {
	t      testing.TB
	body   bytes.Buffer
	starts []int
	count  uint32
}

func newBuilder(tb testing.TB) *builder {
	tb.Helper()

	return &builder{t: tb, body: bytes.Buffer{}, starts: nil, count: 0}
}

// sizeHeader returns the header of an entry.
func sizeHeader(typ gitpack.Type, size int) []byte {
	b := []byte{byte(typ)<<4 | byte(size&0x0f)}
	for size >>= 4; size > 0; size >>= 7 {
		b[len(b)-1] |= 0x80
		b = append(b, byte(size&0x7f))
	}

	return b
}

// number returns n in the form of the sizes of a delta.
func number(n int) []byte {
	b := []byte{byte(n & 0x7f)}
	for n >>= 7; n > 0; n >>= 7 {
		b[len(b)-1] |= 0x80
		b = append(b, byte(n&0x7f))
	}

	return b
}

func deflate(tb testing.TB, content []byte) []byte {
	tb.Helper()

	var b bytes.Buffer

	w := zlib.NewWriter(&b)
	if _, err := w.Write(content); err != nil {
		tb.Fatalf("deflate: %v", err)
	}

	if err := w.Close(); err != nil {
		tb.Fatalf("deflate: %v", err)
	}

	return b.Bytes()
}

// raw adds an entry from its parts, which are not checked.
func (b *builder) raw(parts ...[]byte) *builder {
	b.starts = append(b.starts, 12+b.body.Len())
	b.count++

	for _, p := range parts {
		b.body.Write(p)
	}

	return b
}

func (b *builder) object(typ gitpack.Type, content string) *builder {
	b.t.Helper()

	return b.raw(sizeHeader(typ, len(content)), deflate(b.t, []byte(content)))
}

// offsetDelta adds a delta whose base is the entry with the index base.
func (b *builder) offsetDelta(base int, instructions []byte) *builder {
	b.t.Helper()

	return b.distance(12+b.body.Len()-b.starts[base], instructions)
}

// distance adds an offset delta with any distance to its base.
func (b *builder) distance(n int, instructions []byte) *builder {
	b.t.Helper()

	return b.bigDistance(big.NewInt(int64(n)), instructions)
}

func (b *builder) bigDistance(n *big.Int, instructions []byte) *builder {
	b.t.Helper()

	low, one := big.NewInt(0x7f), big.NewInt(1)
	last := func() byte { return new(big.Int).And(n, low).FillBytes([]byte{0})[0] }

	d := []byte{last()}
	for n = new(big.Int).Rsh(n, 7); n.Sign() > 0; n = new(big.Int).Rsh(n, 7) {
		n = new(big.Int).Sub(n, one)
		d = append([]byte{0x80 | last()}, d...)
	}

	return b.raw(sizeHeader(entryOffset, len(instructions)), d, deflate(b.t, instructions))
}

func (b *builder) refDelta(base string, instructions []byte) *builder {
	b.t.Helper()

	key, err := hex.DecodeString(base)
	if err != nil {
		b.t.Fatalf("base %q: %v", base, err)
	}

	return b.raw(sizeHeader(entryRef, len(instructions)), key, deflate(b.t, instructions))
}

// seal adds the trailer to body.
func seal(body []byte) []byte {
	sum := sha256.Sum256(body)

	return append(bytes.Clone(body), sum[:]...)
}

// unsealed returns the pack with no trailer, with the version and the count.
func (b *builder) unsealed(version, count uint32) []byte {
	head := binary.BigEndian.AppendUint32([]byte("PACK"), version)
	head = binary.BigEndian.AppendUint32(head, count)

	return append(head, b.body.Bytes()...)
}

func (b *builder) pack() []byte {
	return seal(b.unsealed(2, b.count))
}

// blobID returns the ID of a blob in the format SHA-256.
func blobID(content string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "blob %d\x00%s", len(content), content))

	return hex.EncodeToString(sum[:])
}

// spool returns an empty spool file.
func spool(tb testing.TB) *os.File {
	tb.Helper()

	f, err := os.Create(filepath.Join(tb.TempDir(), "spool"))
	if err != nil {
		tb.Fatalf("make the spool: %v", err)
	}

	tb.Cleanup(func() {
		if err := f.Close(); err != nil {
			tb.Errorf("close the spool: %v", err)
		}
	})

	return f
}

// wide returns limits that no small pack reaches.
func wide() gitpack.Limits {
	return gitpack.Limits{Objects: 10_000, Inflated: 1 << 24, Delta: 1 << 20}
}

func read(tb testing.TB, pack []byte, l gitpack.Limits) (*gitpack.Pack, error) {
	tb.Helper()

	return gitpack.Read(tb.Context(), gitpack.Input{
		Data: bytes.NewReader(pack), Size: int64(len(pack)), Format: gitpack.SHA256,
	}, spool(tb), l)
}

// content returns the content of an object that the pack must hold.
func content(tb testing.TB, p *gitpack.Pack, id string, typ gitpack.Type) string {
	tb.Helper()

	r, err := p.Open(id, typ)
	if err != nil {
		tb.Fatalf("Open(%s): %v", id, err)
	}

	b, err := io.ReadAll(r)
	if err != nil {
		tb.Fatalf("read %s: %v", id, err)
	}

	if err = r.Close(); err != nil {
		tb.Fatalf("close %s: %v", id, err)
	}

	size, err := p.Size(id, typ)
	if err != nil || size != int64(len(b)) {
		tb.Fatalf("Size(%s) = %d, %v, want %d", id, size, err, len(b))
	}

	return string(b)
}

// join returns one slice with the parts.
func join(parts ...[]byte) []byte {
	return bytes.Join(parts, nil)
}

// ioError returns io.EOF as it is, because the packages bufio and io compare it
// with ==, and wraps another error.
func ioError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, io.EOF):
		return io.EOF
	default:
		return fmt.Errorf("a read of the test: %w", err)
	}
}
