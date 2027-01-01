package postgres

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/shredcarry"
)

// TestRestoreCopiesEveryShredColumn checks that the column lists of the
// redactions, the tombstones and their shred targets name every column of the
// schema. A restore copies these rows from the live data, and it would lose a
// column that a list does not name.
func TestRestoreCopiesEveryShredColumn(t *testing.T) {
	t.Parallel()

	s := openPlanStore(t)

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

// schemaColumns returns the sorted column names of table in the schema of s.
func schemaColumns(t *testing.T, s *Store, table string) []string {
	t.Helper()

	rows, err := s.pool.Query(t.Context(), `SELECT column_name::text FROM information_schema.columns`+
		` WHERE table_schema = current_schema() AND table_name = $1`, table)
	if err != nil {
		t.Fatalf("read the columns of %s: %v", table, err)
	}

	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the columns of %s: %v", table, err)
	}

	slices.Sort(names)

	return names
}
