package sqlite

import (
	"os"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/history/historytest"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
)

// Layer: the checks of the schema. Each statement goes straight to the
// database, as if the adapter and the domain accepted the value.
func TestShredSchemaRefuses(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)
	historytest.SeedShred(t, s)

	for name, statement := range historytest.ShredSchemaViolations() {
		if _, err := s.conn.ExecContext(t.Context(), statement); !isCheckViolation(err) {
			t.Errorf("%s = %v, want a check violation", name, err)
		}
	}
}

// TestShredWritesAreOneTransaction makes one statement of a try fail: the audit
// entry, or the update of the target or of the record, which then changes no row.
func TestShredWritesAreOneTransaction(t *testing.T) {
	t.Parallel()

	type triggerCase struct {
		statement  string
		recordOnly bool
	}

	triggers := map[string]triggerCase{
		"the audit entry fails": {
			statement: `CREATE TRIGGER spoil BEFORE INSERT ON audit_entries
			BEGIN SELECT RAISE(ABORT, 'injected'); END`,
			recordOnly: false,
		},
		"the update changes no row": {
			statement: `CREATE TRIGGER spoil BEFORE UPDATE ON redaction_targets
			BEGIN SELECT RAISE(IGNORE); END`,
			recordOnly: false,
		},
		"the update of the record changes no row": {
			statement: `CREATE TRIGGER spoil BEFORE UPDATE ON redactions
			BEGIN SELECT RAISE(IGNORE); END`,
			recordOnly: true,
		},
	}

	for name, tc := range triggers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := openInternalTemplated(t)

			run := historytest.RunShredsUndone
			if tc.recordOnly {
				run = historytest.RunShredStartUndone
			}

			run(t, s, func(t *testing.T) {
				t.Helper()

				if _, err := s.conn.ExecContext(t.Context(), tc.statement); err != nil {
					t.Fatalf("make the trigger: %v", err)
				}
			})
		})
	}
}

// TestUpdateRedactionKeyBlobsScopedToNamespace sends the write of the key
// blobs straight to the query, as if the caller skipped the scoped read.
func TestUpdateRedactionKeyBlobsScopedToNamespace(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)
	r := historytest.SeedShred(t, s)
	q := db.New(s.conn)

	n, err := q.UpdateRedactionKeyBlobs(t.Context(), db.UpdateRedactionKeyBlobsParams{
		KeyBlobs: `["keys/other"]`, ID: string(r.ID), Namespace: "other",
	})
	if err != nil || n != 0 {
		t.Errorf("update under another namespace = %d, %v, want 0, nil", n, err)
	}

	n, err = q.UpdateRedactionKeyBlobs(t.Context(), db.UpdateRedactionKeyBlobsParams{
		KeyBlobs: `["keys/acme"]`, ID: string(r.ID), Namespace: "acme",
	})
	if err != nil || n != 1 {
		t.Errorf("update under the namespace = %d, %v, want 1, nil", n, err)
	}
}

// TestDueShredsUsesItsIndex checks that the read of the due targets does not
// scan the targets that are done.
func TestDueShredsUsesItsIndex(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile("queries.sql")
	if err != nil {
		t.Fatalf("read queries.sql: %v", err)
	}

	_, rest, found := strings.Cut(string(data), "-- name: ListDueRedactions :many\n")
	if !found {
		t.Fatal("query ListDueRedactions not found")
	}

	body, _, _ := strings.Cut(rest, ";")
	names := strings.NewReplacer("sqlc.arg(ref)", "?1", "sqlc.arg(now_ms)", "?2", "sqlc.arg(max_rows)", "?3")
	body = names.Replace(body)

	plan := explainPlan(t, openInternalTemplated(t), body, []any{"@live", 1, 1})
	if !slices.ContainsFunc(plan, func(d string) bool { return strings.Contains(d, "INDEX redaction_targets_due") }) ||
		slices.ContainsFunc(plan, func(d string) bool { return strings.Contains(d, "TEMP B-TREE") }) {
		t.Errorf("plan = %q, want the index redaction_targets_due and no sort", plan)
	}
}
