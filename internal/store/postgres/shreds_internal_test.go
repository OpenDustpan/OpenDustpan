package postgres

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/history/historytest"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
)

// Layer: the checks of the schema. Each statement goes straight to the
// database, as if the adapter and the domain accepted the value.
func TestShredSchemaRefuses(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	historytest.SeedShred(t, s)

	for name, statement := range historytest.ShredSchemaViolations() {
		if _, err := s.pool.Exec(t.Context(), statement); !isCheckViolation(err) {
			t.Errorf("%s = %v, want a check violation", name, err)
		}
	}
}

// TestShredWritesAreOneTransaction makes one statement of a try fail: the audit
// entry, or the update of the target or of the record, which then changes no row.
func TestShredWritesAreOneTransaction(t *testing.T) {
	t.Parallel()

	type triggerCase struct {
		statements []string
		recordOnly bool
	}

	triggers := map[string]triggerCase{
		"the audit entry fails": {
			statements: []string{
				`CREATE FUNCTION spoil() RETURNS trigger LANGUAGE plpgsql AS
					'BEGIN RAISE EXCEPTION ''injected''; END'`,
				`CREATE TRIGGER spoil BEFORE INSERT ON audit_entries FOR EACH ROW EXECUTE FUNCTION spoil()`,
			},
			recordOnly: false,
		},
		"the update changes no row": {
			statements: []string{
				`CREATE FUNCTION spoil() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NULL; END'`,
				`CREATE TRIGGER spoil BEFORE UPDATE ON redaction_targets FOR EACH ROW EXECUTE FUNCTION spoil()`,
			},
			recordOnly: false,
		},
		"the update of the record changes no row": {
			statements: []string{
				`CREATE FUNCTION spoil() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NULL; END'`,
				`CREATE TRIGGER spoil BEFORE UPDATE ON redactions FOR EACH ROW EXECUTE FUNCTION spoil()`,
			},
			recordOnly: true,
		},
	}

	for name, tc := range triggers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := openForSavedViews(t)

			run := historytest.RunShredsUndone
			if tc.recordOnly {
				run = historytest.RunShredStartUndone
			}

			run(t, s, func(t *testing.T) {
				t.Helper()

				for _, statement := range tc.statements {
					if _, err := s.pool.Exec(t.Context(), statement); err != nil {
						t.Fatalf("make the trigger: %v", err)
					}
				}
			})
		})
	}
}

// TestUpdateRedactionKeyBlobsScopedToNamespace sends the write of the key
// blobs straight to the query, as if the caller skipped the scoped read.
func TestUpdateRedactionKeyBlobsScopedToNamespace(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	r := historytest.SeedShred(t, s)
	q := db.New(s.pool)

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

// TestDueShredsPlan seeds 20,000 redactions, of which 100 are pending, runs
// ANALYZE and checks that the read of the due targets uses its index and does not
// read the targets that are done.
func TestDueShredsPlan(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	historytest.SeedShred(t, s)

	for _, statement := range []string{
		`INSERT INTO redactions (id, namespace_id, tool, unit_id, kind, item_id, cause, reason, actor_subject,
	actor_token_id, actor_job_id, item_key_id, audit_hash, blob_keys, key_blobs, redacted_at_ms)
SELECT 'rdx-plan-' || n, namespace_id, tool, unit_id, kind, 'plan-' || n, cause, reason, actor_subject,
	actor_token_id, actor_job_id, item_key_id, audit_hash, blob_keys, key_blobs, redacted_at_ms
FROM redactions, generate_series(1, 20000) AS n`,
		`INSERT INTO redaction_targets (redaction_id, ordinal, kind, ref, state, done_at_ms, next_try_at_ms)
SELECT 'rdx-plan-' || n, 0, 'live', '@live', CASE WHEN n <= 100 THEN 'pending' ELSE 'done' END,
	CASE WHEN n <= 100 THEN 0 ELSE 1 END, CASE WHEN n <= 100 THEN n ELSE 0 END
FROM generate_series(1, 20000) AS n`,
		`ANALYZE redactions, redaction_targets, namespaces`,
	} {
		if _, err := s.pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	plan := explainDueShreds(t, s)

	for _, bad := range []string{"Seq Scan on redaction_targets", "Seq Scan on redactions"} {
		if strings.Contains(plan, bad) || !strings.Contains(plan, "redaction_targets_due") {
			t.Errorf("plan holds %q or not the index redaction_targets_due:\n%s", bad, plan)
		}
	}
}

// explainDueShreds returns the plan of ListDueRedactions.
func explainDueShreds(t *testing.T, s *Store) string {
	t.Helper()

	data, err := os.ReadFile("queries.sql")
	if err != nil {
		t.Fatalf("read queries.sql: %v", err)
	}

	_, rest, found := strings.Cut(string(data), "-- name: ListDueRedactions :many\n")
	if !found {
		t.Fatal("query ListDueRedactions not found")
	}

	body, _, _ := strings.Cut(rest, ";")
	body = regexp.MustCompile(`(?m)^--.*$`).ReplaceAllString(body, "")
	names := strings.NewReplacer("sqlc.arg(ref)", "$1", "sqlc.arg(now_ms)", "$2", "sqlc.arg(max_rows)", "$3")

	rows, err := s.pool.Query(t.Context(), "EXPLAIN "+names.Replace(body), "@live", 1000, 10)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}

	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the plan: %v", err)
	}

	return strings.Join(lines, "\n")
}
