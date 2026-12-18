package sqlite

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
)

// TestCheckKeptPrincipalsRefusesMissingNamespaceID sends hostile live rows
// straight to the check of the kept principals of a restore. The check reads
// the namespace ID, not the name. It fails when the check is removed or when
// it compares a name. Defense in depth: the foreign key of the staged table
// refuses the same rows when they are written; this test does not rely on it.
func TestCheckKeptPrincipalsRefusesMissingNamespaceID(t *testing.T) {
	t.Parallel()

	columns := []string{`"id"`, `"namespace_id"`, `"deleted_at_ms"`}
	staged := map[string]bool{"ns-new-acme": true}

	cases := []struct {
		name    string
		columns []string
		row     []any
		want    error
	}{
		{name: "installation", columns: columns, row: []any{"prn-1", nil, nil}, want: nil},
		{name: "staged namespace ID", columns: columns, row: []any{"prn-1", "ns-new-acme", nil}, want: nil},
		{name: "deleted principal is history", columns: columns, row: []any{"prn-1", "ns-gone", int64(5)}, want: nil},
		{
			name:    "missing namespace ID",
			columns: columns,
			row:     []any{"prn-1", "ns-gone", nil},
			want:    backup.ErrRestoreAccessMismatch,
		},
		{
			name:    "old ID of a namespace made again",
			columns: columns,
			row:     []any{"prn-1", "ns-old-acme", nil},
			want:    backup.ErrRestoreAccessMismatch,
		},
		{
			name:    "a name in place of the ID",
			columns: columns,
			row:     []any{"prn-1", "acme", nil},
			want:    backup.ErrRestoreAccessMismatch,
		},
		{name: "empty ID", columns: columns, row: []any{"prn-1", "", nil}, want: backup.ErrRestoreAccessMismatch},
		{name: "ID of another type", columns: columns, row: []any{"prn-1", int64(7), nil}, want: backup.ErrExportRead},
		{
			name:    "no namespace ID column",
			columns: []string{`"id"`, `"namespace"`, `"deleted_at_ms"`},
			row:     []any{"prn-1", "ns-new-acme", nil},
			want:    backup.ErrExportRead,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			live := accessRows{
				columns: map[string][]string{backup.TablePrincipals: tc.columns},
				rows:    map[string][][]any{backup.TablePrincipals: {tc.row}},
			}

			err := checkKeptPrincipals(staged, live)
			if tc.want == nil && err != nil {
				t.Fatalf("check = %v, want nil", err)
			}

			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("check = %v, want %v", err, tc.want)
			}
		})
	}
}
