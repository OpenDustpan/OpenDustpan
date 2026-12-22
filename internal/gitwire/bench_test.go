package gitwire_test

import (
	"fmt"
	"io"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/gitwire"
)

// repeatReader gives the bytes of unit, left times.
type repeatReader struct {
	unit string
	left int
	off  int
}

func (r *repeatReader) Read(p []byte) (int, error) {
	if r.left == 0 {
		return 0, io.EOF
	}

	n := copy(p, r.unit[r.off:])
	if r.off += n; r.off == len(r.unit) {
		r.off = 0
		r.left--
	}

	return n, nil
}

// packStream returns the answer to the command fetch with a pack of size
// bytes, in side-band packets of the largest size. It holds one packet in
// memory, whatever the size.
func packStream(size int) io.Reader {
	const chunk = maxData - 1

	first := band(1, packOf(min(size, chunk)))
	size -= min(size, chunk)

	return io.MultiReader(
		strings.NewReader(pkt("packfile\n")+first),
		&repeatReader{unit: band(1, strings.Repeat("\xa5", chunk)), left: size / chunk, off: 0},
		strings.NewReader(bands(strings.Repeat("\xa5", size%chunk), chunk)+flush),
	)
}

// BenchmarkFetchPack streams a pack through the client to io.Discard. The
// number of allocations must not grow with the size of the pack.
func BenchmarkFetchPack(b *testing.B) {
	for _, size := range []int{1 << 20, 64 << 20} {
		b.Run(fmt.Sprintf("%dMiB", size>>20), func(b *testing.B) {
			doer := newFakeDoer(advertFor(gitwire.SHA1), "")
			doer.answer.body = func() io.Reader { return packStream(size) }

			client, err := gitwire.NewClient(clientOf(doer), 0)
			if err != nil {
				b.Fatal(err)
			}

			req := requestFor(b, gitwire.SHA1)
			req.MaxPack = int64(size)

			b.SetBytes(int64(size))
			b.ReportAllocs()

			for b.Loop() {
				doer.mu.Lock()
				doer.calls = doer.calls[:0]
				doer.mu.Unlock()

				res, fetchErr := client.Fetch(b.Context(), req, io.Discard)
				if fetchErr != nil || res.Size != int64(size) {
					b.Fatalf("Fetch = size %d, %v", res.Size, fetchErr)
				}
			}
		})
	}
}

// TestPackStream checks the answer that the benchmark sends: the client
// takes it, at the byte limit, with the size that the benchmark reports.
func TestPackStream(t *testing.T) {
	t.Parallel()

	for _, size := range []int{32, maxData - 1, maxData, 3*(maxData-1) + 7, 1 << 20} {
		doer := newFakeDoer(advertFor(gitwire.SHA1), "")
		doer.answer.body = func() io.Reader { return packStream(size) }

		req := requestFor(t, gitwire.SHA1)
		req.MaxPack = int64(size)

		if out := fetch(t, doer, req); out.err != nil || len(out.written) != size {
			t.Fatalf("Fetch of a pack of %d bytes = %v with %d bytes", size, out.err, len(out.written))
		}
	}
}
