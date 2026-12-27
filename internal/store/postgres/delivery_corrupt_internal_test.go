package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/storetest"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func TestFollowsDeliveryCorrupt(t *testing.T) {
	t.Parallel()
	s := openPlanStore(t)
	corruptFixture(t, s).Check(t)
}

// refuseUnlocked refuses the row bad of fence in a transaction that holds
// the lock of the namespace held, or none when held is empty. It commits the
// transaction also after a refusal.
func refuseUnlocked(
	ctx context.Context, s *Store, held, fence namespace.Fence, bad storetest.DueRow,
) error {
	lock := held
	if held.Namespace == "" {
		lock = fence
	}
	var refused error
	err := s.inFencedUpdateTx(ctx, lock, func(locked auditlock.Tx) error {
		if held.Namespace == "" {
			locked = auditlock.Tx{}
		}
		refused = refuseCorruptDelivery(ctx, locked, fence, db.FollowsDelivery(bad), storetest.DueNow)
		return nil
	})
	return errors.Join(err, refused)
}

func TestFollowsDeliveryRefusalNeedsTheAuditLock(t *testing.T) {
	t.Parallel()
	for _, none := range []bool{true, false} {
		t.Run(fmt.Sprintf("no lock %t", none), func(t *testing.T) {
			t.Parallel()
			s := openPlanStore(t)
			corruptFixture(t, s).CheckNeedsLock(t, func(fence, other namespace.Fence, bad storetest.DueRow) error {
				if none {
					other.Namespace = ""
				}
				return refuseUnlocked(t.Context(), s, other, fence, bad)
			})
		})
	}
}

// TestFollowsDeliveryRefusalNeedsANamespace holds the lock of the empty namespace,
// so only the check of the audit entry can stop the write.
func TestFollowsDeliveryRefusalNeedsANamespace(t *testing.T) {
	t.Parallel()
	s := openPlanStore(t)
	corruptFixture(t, s).CheckNeedsLock(t, func(_, _ namespace.Fence, bad storetest.DueRow) error {
		return s.inTx(t.Context(), func(q *db.Queries) error {
			locked, err := auditlock.Namespace(t.Context(), q, "")
			if err != nil {
				return err
			}
			nameless := namespace.Fence{Namespace: "", FailoverVersion: 1}
			return refuseCorruptDelivery(t.Context(), locked, nameless, db.FollowsDelivery(bad), storetest.DueNow)
		})
	})
}

func corruptFixture(t *testing.T, s *Store) storetest.CorruptDelivery {
	t.Helper()
	ctx := t.Context()
	fixture := dueFixture(t, s)
	return storetest.CorruptDelivery{
		DeliveryDue: fixture, Audit: s,
		Count: func(sql string, args ...any) int {
			t.Helper()
			var n int
			if err := s.pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		},
		Refuse: func(lock, fence namespace.Fence, old *storetest.DueRow, now int64) error {
			return s.inFencedUpdateTx(ctx, lock, func(locked auditlock.Tx) error {
				if old != nil {
					return refuseCorruptDelivery(ctx, locked, fence, db.FollowsDelivery(*old), now)
				}
				ns, err := locked.Queries().GetNamespaceID(ctx, fence.Namespace.String())
				if err != nil {
					return err
				}
				row, err := locked.Queries().
					LockDueFollowsDelivery(ctx, db.LockDueFollowsDeliveryParams{NamespaceID: ns, NowMs: now})
				if err != nil {
					return err
				}
				return refuseCorruptDelivery(ctx, locked, fence, row, now)
			})
		},
		FailUpdate: func() func() {
			fixture.Seed("ALTER TABLE follows_deliveries ADD CONSTRAINT canary CHECK (outcome <> 'refused') NOT VALID")
			return func() { fixture.Seed("ALTER TABLE follows_deliveries DROP CONSTRAINT canary") }
		},
		FailAudit: func() func() {
			fixture.Seed("ALTER TABLE audit_entries ADD CONSTRAINT canary CHECK (false) NOT VALID")
			return func() { fixture.Seed("ALTER TABLE audit_entries DROP CONSTRAINT canary") }
		},
	}
}
