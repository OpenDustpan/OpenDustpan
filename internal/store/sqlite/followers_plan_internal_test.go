package sqlite

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestDeclaredFollowersPlan checks that the count and the read of the followers
// in a stack delete search the triggers of one namespace. The delete holds
// the write lock, so a scan would let one tenant pay for the rows of all others.
func TestDeclaredFollowersPlan(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)

	for _, tc := range []struct {
		name string
		args []any
	}{
		{"CountDeclaredFollowers :one", []any{"acme", "pulumi", "stk-1"}},
		{"ListDeclaredFollowersOfSource :many", []any{"acme", "pulumi", "stk-1", 1}},
	} {
		plan := explainFollowers(t, s, tc.name, tc.args)

		const want = "SEARCH t USING INDEX triggers_unit (namespace_id=?"
		if !strings.Contains(plan, want) {
			t.Errorf("%s: plan does not hold %q:\n%s", tc.name, want, plan)
		}

		if strings.Contains(plan, "SCAN t\n") || strings.Contains(plan, "SCAN t USING") {
			t.Errorf("%s: plan scans the triggers:\n%s", tc.name, plan)
		}
	}
}

// explainFollowers returns the plan of the query name, which includes its sqlc
// command.
func explainFollowers(t *testing.T, s *Store, name string, args []any) string {
	t.Helper()

	data, err := os.ReadFile("queries.sql")
	if err != nil {
		t.Fatalf("read queries.sql: %v", err)
	}

	_, rest, found := strings.Cut(string(data), "-- name: "+name+"\n")
	if !found {
		t.Fatalf("query %s not found", name)
	}

	body, _, _ := strings.Cut(rest, "\n-- name:")
	body = regexp.MustCompile(`(?m)^--.*$`).ReplaceAllString(body, "")
	body = regexp.MustCompile(`sqlc\.arg\(\w+\)`).ReplaceAllString(body, "?")
	body = strings.TrimSuffix(strings.TrimSpace(body), ";")

	rows, err := s.conn.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+body, args...)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			t.Errorf("close the plan rows: %v", closeErr)
		}
	}()

	var plan strings.Builder

	for rows.Next() {
		var (
			id, parent, unused int
			detail             string
		)

		if scanErr := rows.Scan(&id, &parent, &unused, &detail); scanErr != nil {
			t.Fatalf("read the plan: %v", scanErr)
		}

		plan.WriteString(detail + "\n")
	}

	if err = rows.Err(); err != nil {
		t.Fatalf("read the plan: %v", err)
	}

	return plan.String()
}
