package postgres_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/storetest"
)

// Capture the generated statement so EXPLAIN uses the same SQL and arguments.
type retentionPlan struct {
	db.DBTX

	check func(string, ...any)
}

func (p *retentionPlan) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if p.check != nil {
		p.check(query, args...)
		p.check = nil
	}
	return p.DBTX.Exec(ctx, query, args...)
}

func TestFollowsDeliveryRetention(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to test PostgreSQL", envURL)
	}
	_, raw := openJobTokenStore(t, base)
	ctx := t.Context()
	plan := &retentionPlan{DBTX: raw, check: func(query string, args ...any) {
		s := explain(t, raw, query, args...)
		if !strings.Contains(s, "follows_deliveries_ended") || !strings.Contains(s, "follows_deliveries_latest") {
			t.Fatalf("missing retention index in plan: %s", s)
		}
	}}
	q := db.New(plan)
	f := storetest.DeliveryRetention{
		Seed: func(query string, args ...any) {
			t.Helper()
			if _, err := raw.Exec(ctx, query, args...); err != nil {
				t.Fatalf("seed deliveries: %v", err)
			}
		},
		Count: func(query string, args ...any) int {
			t.Helper()
			var n int
			if err := raw.QueryRow(ctx, query, args...).Scan(&n); err != nil {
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
	checkLockedDelivery(t, raw, f)
}

func checkLockedDelivery(t *testing.T, raw *pgx.Conn, f storetest.DeliveryRetention) {
	t.Helper()
	ctx := t.Context()
	f.Seed(`INSERT INTO follows_deliveries
 SELECT 'ns-a','removed','src',v,'target','user','expired','','',0,'','','',1,e,1,0,'',0,0
 FROM (VALUES ('held',2),('free',3)) AS s(v,e)`)
	locker, err := pgx.ConnectConfig(ctx, raw.Config())
	if err != nil {
		t.Fatalf("open locker: %v", err)
	}
	defer func() {
		if closeErr := locker.Close(ctx); closeErr != nil {
			t.Errorf("close locker: %v", closeErr)
		}
	}()
	tx, err := locker.Begin(ctx)
	if err != nil {
		t.Fatalf("begin lock: %v", err)
	}
	var id string
	const hold = "SELECT version_id FROM follows_deliveries WHERE version_id='held' FOR UPDATE"
	if err = tx.QueryRow(ctx, hold).Scan(&id); err != nil {
		t.Fatalf("lock delivery: %v", err)
	}
	f.Seed("SET lock_timeout = '2s'")
	if n, pruneErr := f.Prune(storetest.RetentionNow, 1); pruneErr != nil || n != 1 {
		t.Fatalf("prune with lock = %d, %v, want 1", n, pruneErr)
	}
	if n := f.Count("SELECT count(*) FROM follows_deliveries WHERE version_id='held'"); n != 1 {
		t.Fatalf("locked count %d, want 1", n)
	}
	if err = tx.Rollback(ctx); err != nil {
		t.Fatalf("unlock: %v", err)
	}
	if n, pruneErr := f.Prune(storetest.RetentionNow, 1); pruneErr != nil || n != 1 {
		t.Fatalf("prune after unlock = %d, %v, want 1", n, pruneErr)
	}
}
