package postgres

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/store/issuercarry"
)

// pgCode returns a server error with code.
func pgCode(code string) error {
	var err pgconn.PgError

	err.Code = code

	return &err
}

// TestUnreadableNamesTheDamageOnly checks that only a missing table or column,
// denied access or damaged content end the signing keys. Other errors abort
// the restore so the operator can retry.
func TestUnreadableNamesTheDamageOnly(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		err  error
		name string
		want bool
	}{
		{name: "no error", err: nil, want: false},
		{name: "a canceled restore", err: context.Canceled, want: false},
		{name: "a missing table", err: pgCode("42P01"), want: true},
		{name: "a table that is closed to the server", err: pgCode("42501"), want: true},
		{name: "damaged content", err: fmt.Errorf("read: %w", pgCode("XX001")), want: true},
		{name: "a missing function", err: pgCode("42883"), want: false},
		{name: "a syntax error", err: pgCode("42601"), want: false},
		{name: "a missing column", err: pgCode("42703"), want: true},
		{name: "a deadlock", err: pgCode("40P01"), want: false},
		{name: "a lock timeout", err: pgCode("55P03"), want: false},
		{name: "a server that stops", err: pgCode("57P01"), want: false},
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

	s := openPlanStore(t)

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
