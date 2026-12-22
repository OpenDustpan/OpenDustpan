package postgres_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestListDeclaredFollowersOfSourcePlan checks that the read of the followers
// in a stack delete does not scan the triggers of all namespaces. The delete
// holds the namespace lock. The test analyzes only the triggers: the planner
// scans them for a join with the namespaces when it has no statistics of the
// namespaces.
func TestListDeclaredFollowersOfSourcePlan(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL plan test", envURL)
	}

	schemaURL := isolatedURL(t, base)
	openURL(t, schemaURL)

	conn, err := pgx.Connect(t.Context(), schemaURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(context.WithoutCancel(t.Context())); closeErr != nil {
			t.Logf("close: %v", closeErr)
		}
	})

	for n, statement := range []string{
		`INSERT INTO namespaces (name, primary_installation, failover_version, created_at_ms, id)
			SELECT 'plan-' || n, 'eu-west', 1, 0, 'ns-plan-' || n FROM generate_series(1, 200) AS n`,
		`INSERT INTO triggers (namespace_id, id, unit_tool, unit_id, kind, preset, cron, source_namespace,
				source_tool, source_unit_id, enabled, last_saver_subject, last_saver_id, created_at_ms, updated_at_ms, paths)
			SELECT 'ns-plan-' || n, 'trigger-' || k, 'opentofu', 'unit-' || k, 'follows', '', '', 'plan-' || n,
				'pulumi', 'source-' || k, 1, 'user', 'user', 0, 0, ''
			FROM generate_series(1, 200) AS n, generate_series(1, 200) AS k`,
		`ANALYZE triggers`,
	} {
		if _, err = conn.Exec(t.Context(), statement); err != nil {
			t.Fatalf("seed triggers, statement %d: %v", n, err)
		}
	}

	query := boundsQuery(t, "ListDeclaredFollowersOfSource")
	for arg, value := range map[string]string{
		"namespace": "$1", "source_tool": "$2", "source_unit_id": "$3", "max_rows": "$4",
	} {
		query = strings.ReplaceAll(query, "sqlc.arg("+arg+")", value)
	}

	plan := explain(t, conn, query, "plan-1", "pulumi", "source-1", 1)
	if !strings.Contains(plan, "on triggers") || strings.Contains(plan, "Seq Scan on triggers") {
		t.Fatalf("the plan does not search the triggers by an index:\n%s", plan)
	}
}
