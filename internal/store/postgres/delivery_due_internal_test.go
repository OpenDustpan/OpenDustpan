package postgres

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/storetest"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func dueFixture(t *testing.T, s *Store) storetest.DeliveryDue {
	t.Helper()
	ctx := t.Context()
	return storetest.DeliveryDue{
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
}

func TestFollowsDeliveryDue(t *testing.T) {
	t.Parallel()
	s := openPlanStore(t)
	dueFixture(t, s).Check(t)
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

func TestFollowsDeliveryUpdate(t *testing.T) {
	t.Parallel()
	s := openPlanStore(t)
	dueFixture(t, s).CheckClaimWrite(t, claimDeliveryTx(t, s, "ns-claim"))
}

func claimDeliveryTx(t *testing.T, s *Store, ns string) storetest.ClaimTx {
	t.Helper()
	ctx := t.Context()
	return func(run func(storetest.DueRow, storetest.ClaimWrite) error) error {
		return s.inFencedTx(ctx, storetest.DeliveryFence(), func(q *db.Queries) error {
			row, err := q.LockDueFollowsDelivery(
				ctx,
				db.LockDueFollowsDeliveryParams{NamespaceID: ns, NowMs: storetest.DueNow},
			)
			if err != nil {
				return err
			}
			return run(
				storetest.DueRow(row),
				func(fence namespace.Fence, old storetest.DueRow, now int64, claim string, next int64) (int64, error) {
					return q.ClaimFollowsDelivery(ctx, db.ClaimFollowsDeliveryParams{
						Namespace: fence.Namespace.String(), FenceVersion: fence.FailoverVersion,
						ClaimID: claim, NextAttemptMs: next,
						NamespaceID: old.NamespaceID, TriggerID: old.TriggerID, VersionID: old.VersionID,
						SourceUnitID: old.SourceUnitID, TargetUnitID: old.TargetUnitID, RunAsID: old.RunAsID,
						PublishedAtMs: old.PublishedAtMs, AttemptCount: old.AttemptCount,
						OldClaimID: old.ClaimID, OldNextAttemptMs: old.NextAttemptMs, NowMs: now,
					})
				},
			)
		})
	}
}

func TestFollowsDeliveryWait(t *testing.T) {
	t.Parallel()
	s := openPlanStore(t)
	ctx := t.Context()
	fixture := storetest.DeliveryWait{
		DeliveryDue: dueFixture(t, s),
		Count: func(query string, args ...any) int {
			t.Helper()
			var n int
			if err := s.pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		},
	}
	fixture.CheckWaitWrite(t, claimDeliveryTx(t, s, "ns-wait"), func(run func(storetest.WaitWrite) error) error {
		return s.inFencedTx(ctx, storetest.DeliveryFence(), func(q *db.Queries) error {
			return run(func(fence namespace.Fence, old storetest.DueRow, p storetest.WaitInput) (int64, error) {
				return q.WaitFollowsDelivery(ctx, db.WaitFollowsDeliveryParams{
					Namespace:        fence.Namespace.String(),
					FenceVersion:     fence.FailoverVersion,
					Reason:           p.Reason,
					LimitName:        p.LimitName,
					LimitValue:       p.LimitValue,
					NowMs:            p.Now,
					NextAttemptMs:    p.Next,
					NamespaceID:      old.NamespaceID,
					TriggerID:        old.TriggerID,
					VersionID:        old.VersionID,
					SourceUnitID:     old.SourceUnitID,
					TargetUnitID:     old.TargetUnitID,
					RunAsID:          old.RunAsID,
					PublishedAtMs:    old.PublishedAtMs,
					AttemptCount:     old.AttemptCount,
					ClaimID:          old.ClaimID,
					OldNextAttemptMs: old.NextAttemptMs,
				})
			})
		})
	})
}
