package sqlite

import (
	"database/sql"
	"errors"
	"testing"

	sqlite3 "github.com/ncruces/go-sqlite3"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/internal/store/storetest"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func dueFixture(t *testing.T, s *Store) storetest.DeliveryDue {
	t.Helper()
	ctx := t.Context()
	return storetest.DeliveryDue{
		Seed: func(query string, args ...any) {
			t.Helper()
			if _, err := s.conn.ExecContext(ctx, query, args...); err != nil {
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
		NoRows: sql.ErrNoRows,
	}
}

func TestFollowsDeliveryDue(t *testing.T) {
	t.Parallel()
	s := openInternalTemplated(t)
	dueFixture(t, s).Check(t)
	checkDueLock(t, s)
}

func checkDueLock(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	other, err := sql.Open("sqlite3", s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := other.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	}()
	other.SetMaxOpenConns(1)
	if _, err = other.ExecContext(ctx, "PRAGMA busy_timeout=0"); err != nil {
		t.Fatal(err)
	}
	const write = `UPDATE follows_deliveries SET reason='competing write'
 WHERE namespace_id='one' AND trigger_id='invalid id'`
	var busy error
	err = s.inTx(ctx, func(q *db.Queries) error {
		_, readErr := q.LockDueFollowsDelivery(
			ctx,
			db.LockDueFollowsDeliveryParams{NamespaceID: "one", NowMs: storetest.DueNow},
		)
		if readErr != nil {
			return readErr
		}
		_, busy = other.ExecContext(ctx, write)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(busy, sqlite3.BUSY) {
		t.Fatalf("concurrent write: %v, want busy", busy)
	}
	res, err := other.ExecContext(ctx, write)
	if err != nil {
		t.Fatal(err)
	}
	if n, countErr := res.RowsAffected(); countErr != nil || n != 1 {
		t.Fatalf("after release: %d rows, %v", n, countErr)
	}
}

func TestFollowsDeliveryUpdate(t *testing.T) {
	t.Parallel()
	s := openInternalTemplated(t)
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
	s := openInternalTemplated(t)
	ctx := t.Context()
	fixture := storetest.DeliveryWait{
		DeliveryDue: dueFixture(t, s),
		Count: func(query string, args ...any) int {
			t.Helper()
			var n int
			if err := s.conn.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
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
