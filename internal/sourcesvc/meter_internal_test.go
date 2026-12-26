package sourcesvc

import (
	"crypto/sha256"
	"errors"
	"io"
	"testing"

	"opendustpan.org/opendustpan/internal/source"
)

// TestMeterLimit starts near the limit, because a pack of that size is too slow for
// a test.
func TestMeterLimit(t *testing.T) {
	t.Parallel()

	m := &meter{to: io.Discard, sum: sha256.New(), size: source.MaxPack - 2}

	if _, err := m.Write([]byte("ab")); err != nil {
		t.Errorf("a pack at the limit: %v", err)
	}

	if _, err := m.Write([]byte("c")); !errors.Is(err, source.ErrTooLarge) {
		t.Errorf("a pack above the limit: %v, want ErrTooLarge", err)
	}
}
