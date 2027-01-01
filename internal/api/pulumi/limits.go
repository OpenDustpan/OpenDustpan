package pulumi

import (
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"strings"

	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/pkg/stack"
)

// DefaultMaxBodyBytesInFlight bounds concurrent large bodies by bytes held
// at once unless configured otherwise.
const DefaultMaxBodyBytesInFlight = bodygate.DefaultMaxInFlight

// writeBusy answers a body that gets no reservation, or that loses it because it
// arrives too slowly. Each CLI version tries a 503 again.
func (h *Handler) writeBusy(w http.ResponseWriter, r *http.Request, err error) {
	bodygate.SetRetryAfter(w)
	h.writeJSON(r.Context(), w, http.StatusServiceUnavailable, errorResponse{
		Code:    http.StatusServiceUnavailable,
		Message: err.Error() + ": try again in one second",
	})
}

// countingReader counts bytes read through it.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)

	return n, err //nolint:wrapcheck // Transparent wrapper: callers must see io.EOF unchanged.
}

// largeReader returns a reader for one large body that streams gzip
// decompression without keeping both forms. The wire is bounded by limit and
// the decompressed stream by limit too, so a gzip bomb cannot exhaust memory.
// The caller decodes from counted and checks counted.n against limit after.
// Only serveBody calls it, so each large body has a reservation.
func largeReader(
	w http.ResponseWriter, r *http.Request, limit int64,
) (*countingReader, func(), error) {
	wire := http.MaxBytesReader(w, r.Body, limit)

	if !strings.Contains(strings.ToLower(r.Header.Get("Content-Encoding")), "gzip") {
		return &countingReader{r: io.LimitReader(wire, limit+1), n: 0}, func() {}, nil
	}

	gz, err := gzip.NewReader(wire)
	if err != nil {
		return nil, nil, fmt.Errorf("read the gzip header: %w", err)
	}

	release := func() {
		_ = gz.Close() //nolint:errcheck // Close after a full read reports nothing actionable.
	}

	return &countingReader{r: io.LimitReader(gz, limit+1), n: 0}, release, nil
}

// checkpointRoute decodes a body of at most the checkpoint size limit into T and
// gives it to use. The reservation covers use too.
func checkpointRoute[T any](h *Handler, owner string, use func(http.ResponseWriter, *T)) bodyRoute[*T] {
	return bodyRoute[*T]{
		owner: owner,
		limit: int64(h.updates.MaxCheckpointBytes()), tooLarge: stack.ErrTooLarge,
		decode: func(d *bodyDecoder) (*T, error) {
			var out T
			if err := d.json.Decode(&out); err != nil {
				return nil, fmt.Errorf("decode the checkpoint: %w", err)
			}

			return &out, nil
		},
		use: use, start: nil,
	}
}
