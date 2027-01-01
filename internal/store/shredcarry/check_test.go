package shredcarry_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/shredcarry"
	"opendustpan.org/opendustpan/pkg/backup"
)

var errScan = errors.New("scan of a column of an unknown type")

// orphanDatabase holds one shred target and no record. A database with foreign
// keys refuses such a row, and a file from outside can hold it.
type orphanDatabase struct{}

func (orphanDatabase) Run(context.Context, string, ...any) error { return nil }

func (orphanDatabase) Read(
	_ context.Context, text string, row func(scan func(dest ...any) error) error, _ ...any,
) error {
	if !strings.Contains(text, "x.ordinal") || !strings.Contains(text, "redaction_targets") {
		return nil
	}

	return row(func(dest ...any) error {
		values := []any{"rdx-orphan", int64(0), int64(0), "live", "@live", "pending"}
		for i, v := range values {
			switch d := dest[i].(type) {
			case *string:
				if text, ok := v.(string); ok {
					*d = text
				}
			case *int64:
				if number, ok := v.(int64); ok {
					*d = number
				}
			default:
				return errScan
			}
		}

		return nil
	})
}

// TestCheckStagedRefusesTargetWithoutRecord checks that a shred target of no
// record stops the restore.
func TestCheckStagedRefusesTargetWithoutRecord(t *testing.T) {
	t.Parallel()

	err := shredcarry.CheckStaged(t.Context(), orphanDatabase{}, "main")
	if err == nil || !errors.Is(err, backup.ErrCorrupt) || !errors.Is(err, shredcarry.ErrForeign) ||
		!strings.Contains(err.Error(), `"rdx-orphan"`) {
		t.Errorf("CheckStaged = %v, want ErrForeign that names the record", err)
	}
}

type canceledDatabase struct{ orphanDatabase }

func (canceledDatabase) Read(context.Context, string, func(func(...any) error) error, ...any) error {
	return context.Canceled
}

func TestCheckStagedReadFailure(t *testing.T) {
	t.Parallel()
	err := shredcarry.CheckStaged(t.Context(), canceledDatabase{orphanDatabase: orphanDatabase{}}, "main")
	if !errors.Is(err, context.Canceled) || errors.Is(err, backup.ErrCorrupt) {
		t.Errorf("CheckStaged = %v, want cancellation without ErrCorrupt", err)
	}
}

type malformedDatabase struct {
	orphanDatabase

	scanErr error
}

func (d malformedDatabase) Read(_ context.Context, text string, row func(func(...any) error) error, _ ...any) error {
	if !strings.Contains(text, "x.ordinal") {
		return nil
	}

	return row(func(...any) error { return d.scanErr })
}

func TestCheckStagedScanFailure(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		err     error
		corrupt bool
	}{
		{err: errScan, corrupt: true},
		{err: context.Canceled, corrupt: false},
		{err: context.DeadlineExceeded, corrupt: false},
	} {
		db := malformedDatabase{orphanDatabase: orphanDatabase{}, scanErr: tc.err}
		err := shredcarry.CheckStaged(t.Context(), db, "main")
		if !errors.Is(err, tc.err) || errors.Is(err, backup.ErrCorrupt) != tc.corrupt {
			t.Errorf("CheckStaged = %v, want %v, corrupt %t", err, tc.err, tc.corrupt)
		}
	}
}
