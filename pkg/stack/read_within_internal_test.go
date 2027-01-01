package stack

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"testing"
)

// TestGunzipWithinItsBound proves that the read takes content of exactly the bound,
// refuses one byte more, and never takes a stream that is cut for a whole one.
func TestGunzipWithinItsBound(t *testing.T) {
	t.Parallel()

	var stored bytes.Buffer

	gz := gzip.NewWriter(&stored)
	if _, err := gz.Write([]byte("0123456789")); err != nil {
		t.Fatal(err)
	}

	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	whole := stored.Bytes()
	size := int64(len(whole))

	for name, tc := range map[string]struct {
		give  []byte
		bound readBound
		ok    bool
	}{
		"exact":              {whole, readBound{blob: size, content: 10}, true},
		"room":               {whole, readBound{blob: size + 5, content: 50}, true},
		"content above":      {whole, readBound{blob: size, content: 9}, false},
		"stored bytes above": {whole, readBound{blob: size - 1, content: 10}, false},
		"cut":                {whole[:size-9], readBound{blob: size, content: 10}, false},
		"no bytes":           {nil, readBound{blob: size, content: 10}, false},
	} {
		got, err := tc.bound.gunzip(io.NopCloser(bytes.NewReader(tc.give)))
		if (err == nil) != tc.ok || (tc.ok && string(got) != "0123456789") || (!tc.ok && got != nil) {
			t.Errorf("%s: %q, %v, want success %t", name, got, err, tc.ok)
		}
	}
}

// failingReader gives some bytes and then an error that is not its end.
type failingReader struct{ err error }

func (r failingReader) Read(p []byte) (int, error) { return copy(p, "ab"), r.err }

// TestReadWithinKeepsTheError proves that a read that fails gives its error and no
// bytes, also for the error of a stream that is cut.
func TestReadWithinKeepsTheError(t *testing.T) {
	t.Parallel()

	for _, want := range []error{io.ErrUnexpectedEOF, io.ErrClosedPipe} {
		if got, err := readWithin(failingReader{want}, 10); !errors.Is(err, want) || got != nil {
			t.Errorf("read = %q, %v, want %v", got, err, want)
		}
	}
}
