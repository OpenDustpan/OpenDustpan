package postgres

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

	st := agentChecksIsolated(t)
	ctx := t.Context()

	const live = "kept_check"

	for _, stmt := range []string{
		"CREATE SCHEMA " + live,
		"CREATE TABLE " + live + ".principals (id text NOT NULL, namespace_id text, deleted_at_ms bigint)",
	} {
		if _, err := st.pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("prepare the live table: %v", err)
		}
	}

	staged := map[string]bool{"ns-new-acme": true}

	cases := []struct {
		name    string
		nsID    *string
		deleted *int64
		want    error
	}{
		{name: "installation", nsID: nil, deleted: nil, want: nil},
		{name: "staged namespace ID", nsID: new("ns-new-acme"), deleted: nil, want: nil},
		{name: "deleted principal is history", nsID: new("ns-gone"), deleted: new(int64(5)), want: nil},
		{name: "missing namespace ID", nsID: new("ns-gone"), deleted: nil, want: backup.ErrRestoreAccessMismatch},
		{
			name:    "old ID of a namespace made again",
			nsID:    new("ns-old-acme"),
			deleted: nil,
			want:    backup.ErrRestoreAccessMismatch,
		},
		{name: "a name in place of the ID", nsID: new("acme"), deleted: nil, want: backup.ErrRestoreAccessMismatch},
		{name: "empty ID", nsID: new(""), deleted: nil, want: backup.ErrRestoreAccessMismatch},
	}

	for _, tc := range cases {
		err := checkKeptPrincipalRow(t, st, live, staged, keptRow{nsID: tc.nsID, deleted: tc.deleted})

		if tc.want == nil && err != nil {
			t.Errorf("%s: check = %v, want nil", tc.name, err)
		}

		if tc.want != nil && !errors.Is(err, tc.want) {
			t.Errorf("%s: check = %v, want %v", tc.name, err, tc.want)
		}
	}
}

// keptRow holds the namespace ID and the delete time of one live principal.
type keptRow struct {
	nsID    *string
	deleted *int64
}

// checkKeptPrincipalRow writes one live principal row in a transaction, runs
// the check of the kept principals on it and rolls the row back.
func checkKeptPrincipalRow(
	t *testing.T, st *Store, live string, staged map[string]bool, row keptRow,
) error {
	t.Helper()

	ctx := t.Context()

	tx, err := st.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	defer func() {
		if rbErr := tx.Rollback(ctx); rbErr != nil {
			t.Errorf("rollback: %v", rbErr)
		}
	}()

	insert := "INSERT INTO " + live + ".principals VALUES ('prn-1', $1, $2)"

	if _, err = tx.Exec(ctx, insert, row.nsID, row.deleted); err != nil {
		t.Fatalf("insert: %v", err)
	}

	return checkKeptPrincipals(ctx, tx, live, staged)
}
