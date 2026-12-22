package sqlite

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestListDeclaredFollowersOfSourcePlan checks that the read of the followers
// in a stack delete searches the triggers of one namespace. The delete holds
// the write lock, so a scan would let one tenant pay for the rows of all others.
func TestListDeclaredFollowersOfSourcePlan(t *testing.T) {
	t.Parallel()

	plan := explainFollowersOfSource(t, openInternalTemplated(t))

	const want = "SEARCH t USING INDEX triggers_unit (namespace_id=?"
	if !strings.Contains(plan, want) {
		t.Fatalf("plan does not hold %q:\n%s", want, plan)
	}

	if strings.Contains(plan, "SCAN t\n") || strings.Contains(plan, "SCAN t USING") {
		t.Fatalf("plan scans the triggers:\n%s", plan)
	}
}

// explainFollowersOfSource returns the plan of ListDeclaredFollowersOfSource.
func explainFollowersOfSource(t *testing.T, s *Store) string {
	t.Helper()

	data, err := os.ReadFile("queries.sql")
	if err != nil {
		t.Fatalf("read queries.sql: %v", err)
	}

	_, rest, found := strings.Cut(string(data), "-- name: ListDeclaredFollowersOfSource :many\n")
	if !found {
		t.Fatal("query ListDeclaredFollowersOfSource not found")
	}

	body, _, _ := strings.Cut(rest, "\n-- name:")
	body = regexp.MustCompile(`(?m)^--.*$`).ReplaceAllString(body, "")
	body = regexp.MustCompile(`sqlc\.arg\(\w+\)`).ReplaceAllString(body, "?")
	body = strings.TrimSuffix(strings.TrimSpace(body), ";")

	rows, err := s.conn.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+body, "acme", "pulumi", "stk-1", 1)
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
