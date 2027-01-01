package secretfile

import (
	"testing"
)

// endless gives bytes with no end and counts them.
type endless struct{ read, limit int }

func (e *endless) Read(p []byte) (int, error) {
	if e.read > e.limit {
		return 0, errEndless
	}

	e.read += len(p)

	return len(p), nil
}

// errEndless stops a read with no limit.
var errEndless = limitTestError("read over the limit")

type limitTestError string

func (e limitTestError) Error() string { return string(e) }

// TestReadLimited proves that the read of a file stops one byte over the limit.
func TestReadLimited(t *testing.T) {
	t.Parallel()

	raw, err := readLimited(&endless{read: 0, limit: 4 * MaxBytes})
	if err != nil || len(raw) != MaxBytes+1 {
		t.Errorf("read %d bytes, %v; want %d", len(raw), err, MaxBytes+1)
	}
}
