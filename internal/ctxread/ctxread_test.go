package ctxread_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"opendustpan.org/opendustpan/internal/ctxread"
)

// TestReadStopsWhenTheContextEnds proves that a read after the end of the
// context reads nothing and returns the error of the context.
func TestReadStopsWhenTheContextEnds(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	src := bytes.NewReader(make([]byte, 10))
	r := ctxread.NewReader(ctx, src)

	n, err := r.Read(make([]byte, 10))
	if n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("Read = %d, %v, want 0 and context.Canceled", n, err)
	}

	if src.Len() != 10 {
		t.Fatalf("the source has %d bytes left, want 10: the read must not consume it", src.Len())
	}
}

// TestReadPassesAtMostOneChunk proves that one Read passes on at most
// ChunkSize bytes, so the context is checked once for each chunk.
func TestReadPassesAtMostOneChunk(t *testing.T) {
	t.Parallel()

	src := bytes.NewReader(make([]byte, 3*ctxread.ChunkSize))
	r := ctxread.NewReader(t.Context(), src)

	n, err := r.Read(make([]byte, 3*ctxread.ChunkSize))
	if err != nil || n != ctxread.ChunkSize {
		t.Fatalf("Read = %d, %v, want %d and no error", n, err, ctxread.ChunkSize)
	}
}

// TestReadKeepsTheEndOfInput proves that the end of the input is io.EOF
// itself, as the callers of an io.Reader compare it.
func TestReadKeepsTheEndOfInput(t *testing.T) {
	t.Parallel()

	r := ctxread.NewReader(t.Context(), bytes.NewReader(nil))

	_, err := r.Read(make([]byte, 1))
	if !errors.Is(err, io.EOF) || errors.Unwrap(err) != nil {
		t.Fatalf("Read = %v, want io.EOF itself, not wrapped", err)
	}
}

// errDecode stands for an error of a decoder that is not the end of a
// context.
var errDecode = errors.New("invalid character")

// TestEndedNamesTheEndOfAContext proves that Ended is true for a cancel and a
// deadline, also when wrapped, and false for any other error.
func TestEndedNamesTheEndOfAContext(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "cancel", err: context.Canceled, want: true},
		{name: "deadline", err: context.DeadlineExceeded, want: true},
		{name: "wrapped cancel", err: fmt.Errorf("decode: %w", context.Canceled), want: true},
		{name: "decode error", err: errDecode, want: false},
		{name: "end of input", err: io.EOF, want: false},
		{name: "no error", err: nil, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := ctxread.Ended(tc.err); got != tc.want {
				t.Fatalf("Ended(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
