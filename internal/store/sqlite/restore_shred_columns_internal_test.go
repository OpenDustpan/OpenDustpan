package sqlite

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/shredcarry"
)

// TestRestoreCopiesEveryShredColumn checks that the column lists of the
// redactions, the tombstones and their shred targets name every column of the
// schema. A restore copies these rows from the live data, and it would lose a
// column that a list does not name.
func TestRestoreCopiesEveryShredColumn(t *testing.T) {
	t.Parallel()

	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := s.Close(); closeErr != nil {
			t.Errorf("close: %v", closeErr)
		}
	})

	for table, columns := range map[string]string{
		"redactions":        shredcarry.RedactionColumns,
		"redaction_targets": "redaction_id, " + shredcarry.RedactionTargetColumns,
		"tombstones":        shredcarry.TombstoneColumns,
		"tombstone_targets": "tombstone_id, " + shredcarry.TombstoneTargetColumns,
	} {
		listed := strings.Split(columns, ", ")
		slices.Sort(listed)

		if got := schemaColumns(t, s, table); !slices.Equal(got, listed) {
			t.Errorf("columns of %s: the schema has %q, the restore copies %q", table, got, listed)
		}
	}
}
