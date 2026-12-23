package postgres

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/storetest"
)

func TestFollowsDeliveryDue(t *testing.T) {
	t.Parallel()
	s := openPlanStore(t)
	ctx := t.Context()
	f := storetest.DeliveryDue{
		Seed: func(query string, args ...any) {
			t.Helper()
			if _, err := s.pool.Exec(ctx, query, args...); err != nil {
				t.Fatal(err)
			}
		},
		Select: func(ns string, now int64) (storetest.DueRow, error) {
			var row db.FollowsDelivery
			err := s.inTx(ctx, func(q *db.Queries) error {
				var readErr error
				row, readErr = q.LockDueFollowsDelivery(
					ctx,
					db.LockDueFollowsDeliveryParams{NamespaceID: ns, NowMs: now},
				)
				return readErr
			})
			return storetest.DueRow(row), err
		},
		NoRows: pgx.ErrNoRows,
	}
	f.Check(t)
	checkDueLock(t, s)
}

func checkDueLock(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	const seed = `INSERT INTO follows_deliveries
 SELECT 'locks',id,'src','v','dst','svc','pending','','',0,'','','',1,0,0,due,'',0,0
 FROM (VALUES ('first',2),('second',3)) AS r(id,due)`
	if _, err := s.pool.Exec(ctx, seed); err != nil {
		t.Fatal(err)
	}
	take := func(want string) pgx.Tx {
		t.Helper()
		tx, err := s.pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { rollbackTestTx(t, tx) })
		if _, err = tx.Exec(t.Context(), "SET LOCAL lock_timeout = '2s'"); err != nil {
			t.Fatal(err)
		}
		row, err := db.New(tx).
			LockDueFollowsDelivery(t.Context(), db.LockDueFollowsDeliveryParams{NamespaceID: "locks", NowMs: 3})
		if err != nil || row.TriggerID != want {
			t.Fatalf("locked %q, %v, want %q", row.TriggerID, err, want)
		}
		return tx
	}
	first := take("first")
	take("second")
	rollbackTestTx(t, first)
	take("first")
}
