package sqlite

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	sqlite3 "github.com/ncruces/go-sqlite3"

	"opendustpan.org/opendustpan/internal/store/issuercarry"
)

// TestUnreadableNamesTheDamageOnly checks that only a missing table and damaged
// content end the signing keys. After each other error a new try of the restore
// can read them.
func TestUnreadableNamesTheDamageOnly(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		err  error
		name string
		want bool
	}{
		{name: "no error", err: nil, want: false},
		{name: "a canceled restore", err: context.Canceled, want: false},
		{name: "a missing table", err: sqlite3.ERROR, want: true},
		{name: "damaged content", err: fmt.Errorf("read: %w", sqlite3.CORRUPT), want: true},
		{name: "a file that is no database", err: sqlite3.NOTADB, want: true},
		{name: "a lock", err: sqlite3.BUSY, want: false},
		{name: "a full disk", err: sqlite3.FULL, want: false},
		{name: "a read error of the disk", err: sqlite3.IOERR, want: false},
	} {
		if got := unreadable(tc.err); got != tc.want {
			t.Errorf("unreadable(%s) = %t, want %t", tc.name, got, tc.want)
		}
	}
}

// TestRestoreCopiesEveryIssuerColumn checks that the column lists of the signing
// keys and their data key name every column of the schema. A restore copies
// these rows from the live data, and it would lose a column that a list does
// not name.
func TestRestoreCopiesEveryIssuerColumn(t *testing.T) {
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
		"issuer_keys": issuercarry.KeyColumns,
		"secret_keys": issuercarry.DataKeyColumns,
	} {
		listed := strings.Split(columns, ", ")
		slices.Sort(listed)

		if got := schemaColumns(t, s, table); !slices.Equal(got, listed) {
			t.Errorf("columns of %s: the schema has %q, the restore copies %q", table, got, listed)
		}
	}
}
