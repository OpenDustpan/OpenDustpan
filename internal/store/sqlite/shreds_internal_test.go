package sqlite

import (
	"os"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/history/historytest"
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

	triggers := map[string]string{
		"the audit entry fails": `CREATE TRIGGER spoil BEFORE INSERT ON audit_entries
			BEGIN SELECT RAISE(ABORT, 'injected'); END`,
		"the update changes no row": `CREATE TRIGGER spoil BEFORE UPDATE ON redaction_targets
			BEGIN SELECT RAISE(IGNORE); END`,
		"the update of the record changes no row": `CREATE TRIGGER spoil BEFORE UPDATE ON redactions
			BEGIN SELECT RAISE(IGNORE); END`,
	}

	for name, statement := range triggers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := openInternalTemplated(t)

			run := historytest.RunShredsUndone
			if strings.Contains(name, "record") {
				run = historytest.RunShredStartUndone
			}

			run(t, s, func(t *testing.T) {
				t.Helper()

				if _, err := s.conn.ExecContext(t.Context(), statement); err != nil {
					t.Fatalf("make the trigger: %v", err)
				}
			})
		})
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
