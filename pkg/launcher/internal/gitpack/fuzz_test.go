package gitpack_test

import (
	"errors"
	"io"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/internal/gitpack"
)

// FuzzRead reads any bytes as the body of a pack with a correct trailer. No
// input makes a panic or another error than those of the package, and an
// accepted pack gives the content of each object that its ID names.
func FuzzRead(f *testing.F) {
	f.Add([]byte("PACK\x00\x00\x00\x02\x00\x00\x00\x00"), "")

	// The start of a valid pack: a blob, a delta by offset and a delta by ID.
	copyIt := join(number(5), number(6), []byte{0x90, 5, 1, '!'})
	f.Add(newBuilder(f).object(gitpack.Blob, "hello").offsetDelta(0, copyIt).unsealed(2, 2), "hello!")
	f.Add(newBuilder(f).refDelta(blobID("hello"), copyIt).object(gitpack.Blob, "hello").
		unsealed(2, 2), "hello!")

	f.Fuzz(func(t *testing.T, body []byte, text string) {
		raw := seal(body)
		limits := gitpack.Limits{Objects: 100, Inflated: 1 << 20, Delta: 1 << 16}

		p, err := read(t, raw, limits)
		if err != nil {
			if !errors.Is(err, gitpack.ErrCorrupt) && !errors.Is(err, gitpack.ErrTooLarge) {
				t.Fatalf("Read = %v, want an error of the package", err)
			}

			return
		}

		r, err := p.Open(blobID(text), gitpack.Blob)
		if err != nil {
			return
		}

		got, err := io.ReadAll(r)
		if err != nil || string(got) != text {
			t.Fatalf("content = %q, %v, want %q", got, err, text)
		}
	})
}
