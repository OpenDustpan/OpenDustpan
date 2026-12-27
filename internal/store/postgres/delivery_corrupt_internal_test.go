package postgres

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/storetest"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func TestFollowsDeliveryCorrupt(t *testing.T) {
	t.Parallel()
	s := openPlanStore(t)
	ctx := t.Context()
	fixture := dueFixture(t, s)
	test := storetest.CorruptDelivery{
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
	test.Check(t)
}
