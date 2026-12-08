package postgres

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// jobTokenQueryText returns the text of the query name from queries.sql, with
// the comments removed and the named arguments turned into numbered ones.
func jobTokenQueryText(t *testing.T, name string, args ...string) string {
	t.Helper()

	data, err := os.ReadFile("queries.sql")
	if err != nil {
		t.Fatalf("read queries.sql: %v", err)
	}

	_, rest, found := strings.Cut(string(data), "-- name: "+name+" :one\n")
	if !found {
		t.Fatalf("query %s not found", name)
	}

	body, _, _ := strings.Cut(rest, "\n-- name:")
	body = regexp.MustCompile(`(?m)^--.*$`).ReplaceAllString(body, "")

	for i, arg := range args {
		body = strings.ReplaceAll(body, "sqlc.arg("+arg+")", "$"+string(rune('1'+i)))
	}

	return strings.TrimSuffix(strings.TrimSpace(body), ";")
}

// TestGetJobTokenReadsOneUnitRowByItsID seeds 20,000 stacks and 20,000
// workspaces, runs ANALYZE and checks that the plan of the job token read does
// not scan the stacks table or the workspaces table. A scan of both tables
// grows with the number of units and runs on each request that carries a job
// token.
func TestGetJobTokenReadsOneUnitRowByItsID(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s := openKeepLockStore(t, testPostgresURL(t))

	for _, stmt := range []string{
		`INSERT INTO namespaces (name, primary_installation, failover_version, created_at_ms, id)
		 VALUES ('plan', 'home', 1, 0, 'ns-plan')`,
		`INSERT INTO stacks (namespace, project, name, version, created_at_ms, updated_at_ms, id)
		 SELECT 'plan', 'p', 's-' || n, 1, 0, 0, 'stk-' || n FROM generate_series(1, 20000) AS n`,
		`INSERT INTO workspaces (id, namespace, name, revision, created_at_ms, updated_at_ms)
		 SELECT 'wsp-' || n, 'plan', 'w-' || n, 1, 0, 0 FROM generate_series(1, 20000) AS n`,
		`ANALYZE stacks`,
		`ANALYZE workspaces`,
	} {
		if _, err := s.pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	for _, tc := range []struct {
		name string
		sql  string
		args []any
	}{
		{
			name: "GetJobToken",
			sql:  jobTokenQueryText(t, "GetJobToken", "digest"),
			args: []any{strings.Repeat("a", 64)},
		},
		{
			name: "GetJobTokenUnitNamespace",
			sql:  jobTokenQueryText(t, "GetJobTokenUnitNamespace", "unit_id", "unit_tool"),
			args: []any{"stk-1", "pulumi"},
		},
	} {
		plan := explainJobTokenQuery(t, s, tc.sql, tc.args)

		for _, bad := range []string{"Seq Scan on stacks", "Seq Scan on workspaces"} {
			if strings.Contains(plan, bad) {
				t.Errorf("%s: the plan holds %q:\n%s", tc.name, bad, plan)
			}
		}
	}
}

// explainJobTokenQuery returns the plan of sql with args.
func explainJobTokenQuery(t *testing.T, s *Store, sql string, args []any) string {
	t.Helper()

	rows, err := s.pool.Query(t.Context(), "EXPLAIN "+sql, args...)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer rows.Close()

	var plan strings.Builder

	for rows.Next() {
		var line string
		if scanErr := rows.Scan(&line); scanErr != nil {
			t.Fatalf("read the plan: %v", scanErr)
		}

		plan.WriteString(line + "\n")
	}

	if err = rows.Err(); err != nil {
		t.Fatalf("read the plan: %v", err)
	}

	return plan.String()
}
