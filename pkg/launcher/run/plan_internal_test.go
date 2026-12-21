package run

import (
	"bytes"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// TestPlanBufferKeepsItsLimit checks the limit of the content that the
// launcher takes from the step child, alone.
func TestPlanBufferKeepsItsLimit(t *testing.T) {
	t.Parallel()

	b := &planBuffer{buf: bytes.Buffer{}, limit: 4}

	if n, err := b.Write([]byte("1234")); n != 4 || err != nil {
		t.Fatalf("write up to the limit = %d, %v", n, err)
	}

	if n, err := b.Write([]byte("5")); n != 0 || !errors.Is(err, stepchild.ErrPlanTooLarge) || b.buf.Len() != 4 {
		t.Fatalf("write above the limit = %d, %v with %d bytes, want ErrPlanTooLarge", n, err, b.buf.Len())
	}
}
