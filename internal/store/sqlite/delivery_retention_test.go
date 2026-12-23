package sqlite_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/internal/store/storetest"
)

// Capture the generated statement so EXPLAIN uses the same SQL and arguments.
type retentionPlan struct {
	db.DBTX

	check func(string, ...any)
}

func (p *retentionPlan) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if p.check != nil {
		p.check(query, args...)
		p.check = nil
	}
	return p.DBTX.ExecContext(ctx, query, args...)
}

func TestFollowsDeliveryRetention(t *testing.T) {
	t.Parallel()
	_, raw := openJobTokenStore(t)
	ctx := t.Context()
	plan := &retentionPlan{DBTX: raw, check: func(query string, args ...any) {
		s := explainPlan(t, raw, query, args...)
		if !strings.Contains(s, "follows_deliveries_ended") || !strings.Contains(s, "follows_deliveries_latest") {
			t.Fatalf("missing retention index in plan: %s", s)
		}
	}}
	q := db.New(plan)
	f := storetest.DeliveryRetention{
		Seed: func(query string, args ...any) {
			t.Helper()
			if _, err := raw.ExecContext(ctx, query, args...); err != nil {
				t.Fatalf("seed deliveries: %v", err)
			}
		},
		Count: func(query string, args ...any) int {
			t.Helper()
			var n int
			if err := raw.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
				t.Fatalf("count deliveries: %v", err)
			}
			return n
		},
		Prune: func(now, written int64) (int64, error) {
			return q.PruneFollowsDeliveries(
				ctx,
				db.PruneFollowsDeliveriesParams{NamespaceID: "ns-a", NowMs: now, Written: written},
			)
		},
	}
	f.Check(t)
}
