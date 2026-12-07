package sqlite

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestRestoreCopiesEveryRunnerControlColumn checks that the column list of
// each control table of the runner protocol, which a restore copies from the
// live data, names every column of the table in the schema. A column that the
// list does not name is lost at a restore: for example the step user of a live
// job session, so that the session then needs no runAs in its step end.
func TestRestoreCopiesEveryRunnerControlColumn(t *testing.T) {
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
		"runner_claims":         runnerClaimColumns,
		"runner_handoff_tokens": runnerHandoffColumns,
		"runner_sessions":       runnerSessionColumns,
		"runner_nonces":         runnerNonceColumns,
	} {
		listed := strings.Split(columns, ",")
		for i := range listed {
			listed[i] = strings.TrimSpace(listed[i])
		}

		slices.Sort(listed)

		if got := schemaColumns(t, s, table); !slices.Equal(got, listed) {
			t.Errorf("columns of %s: the schema has %q, the restore copies %q", table, got, listed)
		}
	}
}

// schemaColumns returns the sorted column names of table in the schema of s.
func schemaColumns(t *testing.T, s *Store, table string) []string {
	t.Helper()

	rows, err := s.conn.QueryContext(t.Context(), `SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		t.Fatalf("read the columns of %s: %v", table, err)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			t.Errorf("close the rows: %v", closeErr)
		}
	}()

	var names []string

	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			t.Fatalf("scan a column of %s: %v", table, err)
		}

		names = append(names, name)
	}

	if err = rows.Err(); err != nil {
		t.Fatalf("read the columns of %s: %v", table, err)
	}

	slices.Sort(names)

	return names
}
