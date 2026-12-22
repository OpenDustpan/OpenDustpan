package sqlite

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
)

// TestDurableClaimUsesOpenIndex proves the claim query reads the partial
// index of the open operations. SQLite uses a partial index only when the
// query holds the WHERE term of the index, and a claim runs under the write
// lock, so a scan of every ended operation would hold every writer.
func TestDurableClaimUsesOpenIndex(t *testing.T) {
	t.Parallel()

	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := s.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	query, args := durableClaimQuery(durable.ClaimRequest{
		Owner:        "instance-a",
		Kinds:        []durable.Kind{"kind-a", "kind-b"},
		MaxVersions:  map[durable.Kind]int{"kind-b": 1},
		Lease:        time.Minute,
		TakeCanceled: false,
	}, 0, `{"region":"eu-west"}`)

	plan := explainPlan(t, s, query, args)

	if !slices.ContainsFunc(plan, func(d string) bool { return strings.Contains(d, "durable_operations_open") }) {
		t.Fatalf("claim query plan = %q, want the index durable_operations_open", plan)
	}
}

// TestDurableCountUsesOpenKindIndex proves the count of the poll candidates
// reads the partial index of the open operations by kind, so the count does
// not read the open operations of other kinds.
func TestDurableCountUsesOpenKindIndex(t *testing.T) {
	t.Parallel()

	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := s.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	query, args := durableCountQuery(durable.ClaimRequest{
		Owner:        "instance-a",
		Kinds:        []durable.Kind{"kind-a", "kind-b"},
		MaxVersions:  map[durable.Kind]int{"kind-b": 1},
		Lease:        time.Minute,
		TakeCanceled: false,
	}, 0, `{"region":"eu-west"}`, 1024)

	plan := explainPlan(t, s, query, args)
	if !slices.ContainsFunc(plan, func(d string) bool { return strings.Contains(d, "durable_operations_open_kind") }) {
		t.Fatalf("count query plan = %q, want the index durable_operations_open_kind", plan)
	}
}

// TestKeepControlStatementsCoverControlTables proves the swap of a restore
// clears and copies every table of backup.ControlTables. The durable
// operations and steps are cleared row by row: the second pass deletes each
// row that the live database does not hold.
func TestKeepControlStatementsCoverControlTables(t *testing.T) {
	t.Parallel()

	for _, table := range backup.ControlTables {
		clears := slices.ContainsFunc(keepControlStatements, func(stmt string) bool {
			delta := "DELETE FROM main." + table + " AS t WHERE NOT EXISTS (SELECT 1 FROM live." + table + " "

			return stmt == "DELETE FROM main."+table || strings.HasPrefix(stmt, delta)
		})
		copies := slices.ContainsFunc(keepControlStatements, func(stmt string) bool {
			return strings.HasPrefix(stmt, "INSERT INTO main."+table+" ") &&
				strings.Contains(stmt, " FROM live."+table)
		})

		if !clears || !copies {
			t.Errorf("control table %s: cleared %v, copied %v, want both", table, clears, copies)
		}
	}
}

// explainPlan returns the details of the query plan of query.
func explainPlan(t *testing.T, s *Store, query string, args []any) []string {
	t.Helper()

	rows, err := s.conn.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("explain the query: %v", err)
	}

	defer func() {
		_ = rows.Close() //nolint:errcheck // rows.Err below reports a read failure.
	}()

	var plan []string

	for rows.Next() {
		var (
			id, parent, unused int
			detail             string
		)

		if scanErr := rows.Scan(&id, &parent, &unused, &detail); scanErr != nil {
			t.Fatalf("read the plan: %v", scanErr)
		}

		plan = append(plan, detail)
	}

	if rowsErr := rows.Err(); rowsErr != nil {
		t.Fatalf("read the plan: %v", rowsErr)
	}

	return plan
}
