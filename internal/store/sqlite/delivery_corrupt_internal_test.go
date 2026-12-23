package sqlite

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/internal/store/storetest"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func TestFollowsDeliveryCorrupt(t *testing.T) {
	t.Parallel()
	s := openInternalTemplated(t)
	ctx := t.Context()
	fixture := dueFixture(t, s)
	test := storetest.CorruptDelivery{
		DeliveryDue: fixture, Audit: s,
		Count: func(sql string, args ...any) int {
			t.Helper()
			var n int
			if err := s.conn.QueryRowContext(ctx, sql, args...).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		},
		Refuse: func(lock, fence namespace.Fence, old *storetest.DueRow, now int64) error {
			return s.inFencedTx(ctx, lock, func(q *db.Queries) error {
				if old != nil {
					return refuseCorruptDelivery(ctx, q, fence, db.FollowsDelivery(*old), now)
				}
				ns, err := q.GetNamespaceID(ctx, fence.Namespace.String())
				if err != nil {
					return err
				}
				row, err := q.LockDueFollowsDelivery(ctx, db.LockDueFollowsDeliveryParams{NamespaceID: ns, NowMs: now})
				if err != nil {
					return err
				}
				return refuseCorruptDelivery(ctx, q, fence, row, now)
			})
		},
		FailUpdate: func() func() {
			fixture.Seed(
				"CREATE TRIGGER canary BEFORE UPDATE ON follows_deliveries BEGIN SELECT RAISE(ABORT,'canary'); END",
			)
			return func() { fixture.Seed("DROP TRIGGER canary") }
		},
		FailAudit: func() func() {
			fixture.Seed("CREATE TRIGGER canary BEFORE INSERT ON audit_entries BEGIN SELECT RAISE(ABORT,'canary'); END")
			return func() { fixture.Seed("DROP TRIGGER canary") }
		},
	}
	test.Check(t)
}
