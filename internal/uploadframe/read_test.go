package uploadframe_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"testing"
	"testing/iotest"

	"opendustpan.org/opendustpan/internal/uploadframe"
)

const limit = 256 << 20

func frame(display, saved string) []byte {
	b := binary.BigEndian.AppendUint64(nil, uint64(len(display)))
	b = binary.BigEndian.AppendUint64(b, uint64(len(saved)))
	d, a := sha256.Sum256([]byte(display)), sha256.Sum256([]byte(saved))
	b = append(b, d[:]...)
	b = append(b, a[:]...)
	b = append(b, display...)
	return append(b, saved...)
}

func TestUploadParts(t *testing.T) {
	t.Parallel()
	const display, saved = " {\r\n} \n", "\x00\xff\x01\n"
	b := frame(display, saved)
	for name, length := range map[string]int64{"known": int64(len(b)), "chunked": -1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var d, a bytes.Buffer
			body := iotest.OneByteReader(iotest.DataErrReader(bytes.NewReader(b)))
			if err := uploadframe.Read(body, length, &d, &a); err != nil {
				t.Fatal(err)
			}
			if d.String() != display || a.String() != saved {
				t.Fatal("part bytes changed")
			}
		})
	}
}

func TestUploadPartsLengths(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		d, a   uint64
		length int64
		want   error
	}{
		{"empty display", 0, 1, -1, uploadframe.ErrInvalid},
		{"empty saved", 1, 0, -1, uploadframe.ErrInvalid},
		{"large display", limit + 1, 1, -1, uploadframe.ErrTooLarge},
		{"large saved", 1, limit + 1, -1, uploadframe.ErrTooLarge},
		{"overflow display", math.MaxUint64, 1, -1, uploadframe.ErrTooLarge},
		{"overflow saved", 1, math.MaxUint64, -1, uploadframe.ErrTooLarge},
		{"negative", 1, 1, -2, uploadframe.ErrInvalid},
		{"too short", 1, 1, 81, uploadframe.ErrInvalid},
		{"too long", 1, 1, 83, uploadframe.ErrInvalid},
		{"over total", 1, 1, 81 + 2*limit, uploadframe.ErrTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := frame("d", "a")
			binary.BigEndian.PutUint64(b, tc.d)
			binary.BigEndian.PutUint64(b[8:], tc.a)
			body := bytes.NewReader(b)
			var out bytes.Buffer
			err := uploadframe.Read(body, tc.length, &out, &out)
			if !errors.Is(err, tc.want) || out.Len() != 0 ||
				body.Len() < 2 || tc.length < -1 && body.Len() != len(b) {
				t.Fatalf("length check returned %v, read %d and wrote %d bytes", err, len(b)-body.Len(), out.Len())
			}
		})
	}
}

func TestUploadPartsBody(t *testing.T) {
	t.Parallel()
	b := frame("d", "a")
	corrupt := func(i int) []byte {
		c := bytes.Clone(b)
		c[i] ^= 1
		return c
	}
	for _, tc := range []struct {
		name string
		data []byte
		want error
		left int
	}{
		{"short header", b[:79], uploadframe.ErrInvalid, 0},
		{"short display", b[:80], uploadframe.ErrInvalid, 0},
		{"short saved", b[:81], uploadframe.ErrInvalid, 0},
		{"extra", append(bytes.Clone(b), 1, 2), uploadframe.ErrInvalid, 1},
		{"digest and extra", append(corrupt(16), 1), uploadframe.ErrInvalid, 0},
		{"swapped", append(bytes.Clone(b[:80]), 'a', 'd'), uploadframe.ErrDigest, 0},
		{"display hash", corrupt(16), uploadframe.ErrDigest, 0},
		{"saved hash", corrupt(48), uploadframe.ErrDigest, 0},
		{"display bytes", corrupt(80), uploadframe.ErrDigest, 0},
		{"saved bytes", corrupt(81), uploadframe.ErrDigest, 0},
		{"minimum", b, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := bytes.NewReader(tc.data)
			err := uploadframe.Read(body, -1, io.Discard, io.Discard)
			if !errors.Is(err, tc.want) ||
				body.Len() != tc.left {
				t.Fatalf("got %v with %d bytes left", err, body.Len())
			}
		})
	}
}

type failedWriter struct{ err error }

func (w failedWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return len(p), w.err
	}
	return len(p) - 1, nil
}

func TestUploadPartsIO(t *testing.T) {
	t.Parallel()
	b := frame("d", "a")
	failure := errCanary
	for _, end := range []int{0, 80, 81, 82} {
		body := io.MultiReader(bytes.NewReader(b[:end]), iotest.ErrReader(failure))
		err := uploadframe.Read(body, -1, io.Discard, io.Discard)
		if err == nil || !errors.Is(err, uploadframe.ErrRead) ||
			err.Error() != uploadframe.ErrRead.Error() {
			t.Fatalf("read at %d returned the wrong error", end)
		}
	}
	for _, tc := range []struct {
		name           string
		display, saved io.Writer
		left           int
	}{
		{"short display", failedWriter{err: nil}, io.Discard, 1},
		{"short saved", io.Discard, failedWriter{err: nil}, 0},
		{"failed display", failedWriter{err: failure}, io.Discard, 1},
		{"failed saved", io.Discard, failedWriter{err: failure}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := bytes.NewReader(b)
			err := uploadframe.Read(body, -1, tc.display, tc.saved)
			if err == nil || !errors.Is(err, uploadframe.ErrStage) || err.Error() != uploadframe.ErrStage.Error() ||
				body.Len() != tc.left {
				t.Fatal("did not stop at the failed write")
			}
		})
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestUploadPartsMaximum(t *testing.T) {
	t.Parallel()
	b := binary.BigEndian.AppendUint64(nil, limit)
	b = binary.BigEndian.AppendUint64(b, limit)
	h := sha256.New()
	if _, err := io.CopyN(h, zeros{}, limit); err != nil {
		t.Fatal(err)
	}
	b = h.Sum(b)
	b = h.Sum(b)
	for _, extra := range []int64{0, 2} {
		src := &io.LimitedReader{R: zeros{}, N: 2*limit + extra}
		body := io.MultiReader(bytes.NewReader(b), src)
		err := uploadframe.Read(body, 80+2*limit, io.Discard, io.Discard)
		if extra == 0 && err != nil {
			t.Fatal(err)
		}
		if extra > 0 && (!errors.Is(err, uploadframe.ErrTooLarge) || src.N != 1) {
			t.Fatal("expected one probe byte beyond the limit")
		}
	}
}

var errCanary = errors.New("private canary")

type lastByteFailure struct{ io.Reader }

func (r lastByteFailure) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n == 1 {
		return n, errCanary
	}
	if err != nil {
		return n, errCanary
	}
	return n, nil
}

func TestUploadPartsReadFailureWithData(t *testing.T) {
	t.Parallel()
	body := lastByteFailure{Reader: bytes.NewReader(frame("dd", "a"))}
	var saved bytes.Buffer
	err := uploadframe.Read(body, -1, io.Discard, &saved)
	if err == nil || !errors.Is(err, uploadframe.ErrRead) || saved.Len() != 0 {
		t.Fatal("accepted bytes from a failed read")
	}
}

type stalled struct{}

func (stalled) Read([]byte) (int, error) { return 0, nil }

func TestUploadPartsStalled(t *testing.T) {
	t.Parallel()
	if err := uploadframe.Read(stalled{}, -1, io.Discard, io.Discard); !errors.Is(err, uploadframe.ErrRead) {
		t.Fatal("expected a read failure")
	}
}

func TestUploadPartsProbeFailure(t *testing.T) {
	t.Parallel()
	body := io.MultiReader(bytes.NewReader(frame("d", "a")), iotest.ErrReader(errors.Join(io.EOF, errCanary)))
	if err := uploadframe.Read(body, -1, io.Discard, io.Discard); !errors.Is(err, uploadframe.ErrRead) {
		t.Fatal("accepted a failed probe")
	}
}
