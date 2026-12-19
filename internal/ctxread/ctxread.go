// Package ctxread gives a reader that stops when its context ends. A decoder
// that reads a large document through it checks the context once for each
// chunk, so a canceled request stops the read of the document.
package ctxread

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// ChunkSize is the largest number of bytes that one Read of a Reader passes
// on. A decoder that asks for more gets at most ChunkSize, so the reader
// checks the context at least once for each ChunkSize bytes.
const ChunkSize = 64 << 10

// Reader reads from an io.Reader and checks a context before each read.
// Make it with NewReader.
type Reader struct {
	// ended is the Err method of the context of the caller.
	ended func() error
	r     io.Reader
}

// NewReader returns a Reader that reads r until ctx ends.
func NewReader(ctx context.Context, r io.Reader) *Reader {
	return &Reader{ended: ctx.Err, r: r}
}

// Read reads at most ChunkSize bytes into p. It reads nothing and returns the
// error of the context, wrapped, when the context has ended.
func (c *Reader) Read(p []byte) (int, error) {
	if err := c.ended(); err != nil {
		return 0, fmt.Errorf("read stopped: %w", err)
	}

	if len(p) > ChunkSize {
		p = p[:ChunkSize]
	}

	n, err := c.r.Read(p)
	if errors.Is(err, io.EOF) {
		// io.Reader callers compare the end of input with ==, so it stays
		// unwrapped.
		return n, io.EOF
	}

	if err != nil {
		return n, fmt.Errorf("read: %w", err)
	}

	return n, nil
}

// Ended reports whether err comes from the end of a context: a cancel or a
// deadline. A caller uses it to tell a read that the context stopped from a
// document that does not decode.
func Ended(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}
