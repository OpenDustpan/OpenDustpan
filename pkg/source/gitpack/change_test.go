package gitpack_test

import (
	"bytes"
	"compress/zlib"
	"crypto/rand"
	"errors"
	"io"
	"runtime"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/source/gitpack"
)

// stored returns content as a zlib stream with no compression.
func stored(tb testing.TB, content []byte) []byte {
	tb.Helper()

	var b bytes.Buffer

	w, err := zlib.NewWriterLevel(&b, zlib.NoCompression)
	if err != nil {
		tb.Fatalf("make a zlib writer: %v", err)
	}

	if _, err = w.Write(content); err != nil {
		tb.Fatalf("deflate: %v", err)
	}

	if err = w.Close(); err != nil {
		tb.Fatalf("deflate: %v", err)
	}

	return b.Bytes()
}

// counting counts the bytes that Read takes from a pack.
type counting struct {
	*bytes.Reader

	n int64
}

func (c *counting) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.Reader.ReadAt(p, off)
	c.n += int64(n)

	return n, err //nolint:wrapcheck // The reader compares io.EOF.
}

// TestLongEntryStops proves that an entry that is longer than its header says
// stops the work, and not only fails after all of it.
func TestLongEntryStops(t *testing.T) {
	t.Parallel()

	long := make([]byte, 4<<20)
	if _, err := rand.Read(long); err != nil {
		t.Fatalf("make the content: %v", err)
	}

	raw := newBuilder(t).raw(sizeHeader(gitpack.Blob, 1), stored(t, long)).pack()
	data := &counting{Reader: bytes.NewReader(raw), n: 0}

	_, err := gitpack.Read(
		t.Context(),
		gitpack.Input{Data: data, Size: int64(len(raw)), Format: gitpack.SHA1},
		spool(t),
		wide(),
	)
	if !errors.Is(err, gitpack.ErrCorrupt) {
		t.Errorf("Read = %v, want ErrCorrupt", err)
	}

	if data.n > 256<<10 {
		t.Errorf("Read took %d of %d bytes, want it to stop at the first ones", data.n, len(raw))
	}
}

// TestDeltaMakesItsOwnBase proves that a delta whose result is its own base
// ends. The limit of the inflated bytes ends the test when the guard is gone.
func TestDeltaMakesItsOwnBase(t *testing.T) {
	t.Parallel()

	raw := newBuilder(t).object(gitpack.Blob, "hello").
		refDelta(blobID("hello"), join(number(5), number(5), []byte{0x90, 5})).pack()

	p, err := read(t, raw, gitpack.Limits{Objects: 2, Inflated: 100, Delta: 5})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	if got := content(t, p, blobID("hello"), gitpack.Blob); got != "hello" {
		t.Errorf("content = %q, want hello", got)
	}
}

// TestDeltaMemory proves that a base is one time in memory.
//
//nolint:paralleltest // The count of the allocated bytes is for the process.
func TestDeltaMemory(t *testing.T) {
	const size = 32 << 20

	raw := newBuilder(t).object(gitpack.Blob, strings.Repeat("a", size)).
		offsetDelta(0, join(number(size), number(1), []byte{0x90, 1})).pack()
	file := spool(t)

	var before, after runtime.MemStats

	runtime.ReadMemStats(&before)

	_, err := gitpack.Read(
		t.Context(),
		gitpack.Input{Data: bytes.NewReader(raw), Size: int64(len(raw)), Format: gitpack.SHA1},
		file,
		gitpack.Limits{Objects: 2, Inflated: 2 * size, Delta: size},
	)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	runtime.ReadMemStats(&after)

	if got := after.TotalAlloc - before.TotalAlloc; got > size*3/2 {
		t.Errorf("Read allocated %d bytes for a base of %d bytes", got, size)
	}
}

func TestPresetDictionary(t *testing.T) {
	t.Parallel()

	// The dictionary bit, the header checksum, and the checksum of an empty
	// dictionary.
	plain := deflate(t, []byte("hello"))
	stream := join([]byte{0x78, 0xbb, 0, 0, 0, 1}, plain[2:])

	for name, b := range map[string]*builder{
		"first entry": newBuilder(t),
		"later entry": newBuilder(t).object(gitpack.Blob, "x"),
	} {
		_, err := read(t, b.raw(sizeHeader(gitpack.Blob, 5), stream).pack(), wide())
		if !errors.Is(err, gitpack.ErrCorrupt) {
			t.Errorf("%s with a preset dictionary: Read = %v, want ErrCorrupt", name, err)
		}
	}
}

// swapped gives other bytes after Read took the trailer.
type swapped struct {
	first, then []byte
	done        bool
}

func (s *swapped) ReadAt(p []byte, off int64) (int, error) {
	data := s.first
	if s.done {
		data = s.then
	}

	s.done = s.done || off == int64(len(s.first)-20)

	return bytes.NewReader(data).ReadAt(p, off) //nolint:wrapcheck // The reader compares io.EOF.
}

// TestDeltaGrowsAfterCheck proves that the second read of a delta takes no more
// instructions than the first one checked.
func TestDeltaGrowsAfterCheck(t *testing.T) {
	t.Parallel()

	short := join(number(10), number(10), []byte{0x90, 10})
	long := join(number(10), number(14), []byte{0x90, 10, 4}, []byte("evil"))

	b := newBuilder(t).object(gitpack.Blob, "0123456789").offsetDelta(0, short)
	at := 12 + b.body.Len() - len(deflate(t, short))
	first := b.object(gitpack.Blob, rand.Text()+rand.Text()).pack()
	then := bytes.Clone(first)
	copy(then[at:], deflate(t, long))

	_, err := gitpack.Read(
		t.Context(),
		gitpack.Input{
			Data: &swapped{first: first, then: then, done: false}, Size: int64(len(first)), Format: gitpack.SHA1,
		},
		spool(t),
		wide(),
	)
	if !errors.Is(err, gitpack.ErrCorrupt) {
		t.Errorf("Read of a pack that changed = %v, want ErrCorrupt", err)
	}
}

// opened returns the reader of the only blob of a pack, after change changed the
// bytes of the pack.
func opened(t *testing.T, text string, change func(raw []byte)) io.ReadCloser {
	t.Helper()

	raw := newBuilder(t).raw(sizeHeader(gitpack.Blob, len(text)), stored(t, []byte(text))).
		object(gitpack.Blob, "after it").pack()

	p, err := read(t, raw, wide())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	change(raw)

	r, err := p.Open(blobID(text), gitpack.Blob)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	return r
}

// TestExactRead proves that a caller that reads exactly the size of an object
// gets the check of the content too, and that the error stays.
func TestExactRead(t *testing.T) {
	t.Parallel()

	const text = "0123456789"

	place := func(raw []byte) int { return bytes.Index(raw, []byte(text)) }

	for name, change := range map[string]func(raw []byte){
		"other content":  func(raw []byte) { raw[place(raw)] = 'x' },
		"other checksum": func(raw []byte) { raw[12+len(stored(t, []byte(text)))] ^= 1 },
		"more content": func(raw []byte) {
			longer := stored(t, []byte(text+"more"))
			copy(raw[13:], longer)
		},
	} {
		r := opened(t, text, change)

		if _, err := io.CopyN(io.Discard, r, int64(len(text))); !errors.Is(err, gitpack.ErrCorrupt) {
			t.Errorf("%s: a read of the exact size = %v, want ErrCorrupt", name, err)
		}

		if _, err := r.Read(make([]byte, 1)); !errors.Is(err, gitpack.ErrCorrupt) {
			t.Errorf("%s: the next read = %v, want ErrCorrupt", name, err)
		}
	}

	r := opened(t, text, func([]byte) {})
	if _, err := io.CopyN(io.Discard, r, int64(len(text))); err != nil {
		t.Errorf("a read of the exact size = %v", err)
	}
}

func TestReadAfterClose(t *testing.T) {
	t.Parallel()

	r := opened(t, "0123456789", func([]byte) {})
	if err := r.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if n, err := r.Read(make([]byte, 4)); n != 0 || !errors.Is(err, io.EOF) {
		t.Errorf("Read after Close = %d, %v, want 0, io.EOF", n, err)
	}
}

// laterBroken works until broken is set.
type laterBroken struct {
	gitpack.Spool

	broken bool
}

func (l *laterBroken) ReadAt(p []byte, off int64) (int, error) {
	if l.broken {
		return 0, errDisk
	}

	return l.Spool.ReadAt(p, off) //nolint:wrapcheck // The reader compares io.EOF.
}

// TestOpenDiskError proves that an error of the pack file or of the spool is not
// reported as a corrupt pack.
func TestOpenDiskError(t *testing.T) {
	t.Parallel()

	raw := newBuilder(t).object(gitpack.Blob, "0123456789").
		offsetDelta(0, join(number(10), number(11), []byte{0x90, 10, 1, 'x'})).pack()

	file := spool(t)
	if _, err := file.Write(raw); err != nil {
		t.Fatalf("write the pack: %v", err)
	}

	pack, made := &laterBroken{Spool: file, broken: false}, &laterBroken{Spool: spool(t), broken: false}

	p, err := gitpack.Read(
		t.Context(), gitpack.Input{Data: pack, Size: int64(len(raw)), Format: gitpack.SHA1}, made, wide(),
	)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	pack.broken, made.broken = true, true

	for _, id := range []string{blobID("0123456789"), blobID("0123456789x")} {
		r, err := p.Open(id, gitpack.Blob)
		if err == nil {
			_, err = io.ReadAll(r)
		}

		if !errors.Is(err, errDisk) || errors.Is(err, gitpack.ErrCorrupt) {
			t.Errorf("read of %s = %v, want the error of the file", id, err)
		}
	}
}

// partOnce gives a part of the first read with an error, and then works.
type partOnce struct {
	gitpack.Spool

	fail bool
}

func (o *partOnce) ReadAt(p []byte, off int64) (int, error) {
	if o.fail {
		o.fail = false

		n, err := o.Spool.ReadAt(p[:min(4, len(p))], off)

		return n, errors.Join(err, errDisk)
	}

	return o.Spool.ReadAt(p, off) //nolint:wrapcheck // The reader compares io.EOF.
}

// TestErrorStays proves that a read after an error does not go on: the bytes of
// the failed read would be missing, and the ID would still be correct.
func TestErrorStays(t *testing.T) {
	t.Parallel()

	raw := newBuilder(t).object(gitpack.Blob, "0123456789").
		offsetDelta(0, join(number(10), number(11), []byte{0x90, 10, 1, 'x'})).pack()
	made := &partOnce{Spool: spool(t), fail: false}

	p, err := gitpack.Read(
		t.Context(),
		gitpack.Input{Data: bytes.NewReader(raw), Size: int64(len(raw)), Format: gitpack.SHA1},
		made,
		wide(),
	)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	r, err := p.Open(blobID("0123456789x"), gitpack.Blob)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	made.fail = true

	for range 2 {
		if b, err := io.ReadAll(r); len(b) != 0 || !errors.Is(err, errDisk) {
			t.Errorf("read = %q, %v, want no bytes and the error of the file", b, err)
		}
	}
}

// TestShortSpool proves that a spool that lost its end does not end a read in
// silence, or never.
func TestShortSpool(t *testing.T) {
	t.Parallel()

	raw := newBuilder(t).object(gitpack.Blob, "0123456789").
		offsetDelta(0, join(number(10), number(11), []byte{0x90, 10, 1, 'x'})).pack()
	file := spool(t)

	p, err := gitpack.Read(
		t.Context(),
		gitpack.Input{Data: bytes.NewReader(raw), Size: int64(len(raw)), Format: gitpack.SHA1},
		file,
		wide(),
	)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	if err = file.Truncate(5); err != nil {
		t.Fatalf("truncate the spool: %v", err)
	}

	r, err := p.Open(blobID("0123456789x"), gitpack.Blob)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	if _, err = io.ReadAll(r); !errors.Is(err, gitpack.ErrCorrupt) {
		t.Errorf("read of a short spool = %v, want ErrCorrupt", err)
	}
}
