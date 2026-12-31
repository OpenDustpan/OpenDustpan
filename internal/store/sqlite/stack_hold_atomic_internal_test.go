package sqlite

import (
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/internal/store/storetest"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
	"opendustpan.org/opendustpan/pkg/stack"
)

func TestIdleStackHoldCommit(t *testing.T) {
	t.Parallel()
	s := openInternalTemplated(t)
	storetest.CheckIdleStackCommit(t, s, stackHoldFixture(t, s))
}

func TestActiveStackHoldCommit(t *testing.T) {
	t.Parallel()
	s := openInternalTemplated(t)
	storetest.CheckActiveStackCommit(t, s, stackHoldFixture(t, s))
}

func stackHoldFixture(t *testing.T, s *Store) storetest.StackHoldFixture {
	t.Helper()
	ctx := t.Context()
	return storetest.StackHoldFixture{
		Keys: s.Idempotency(idempotencytest.TestWrapper(t, 1)),
		Seed: func(stmt string, args ...any) { coExec(t, s, stmt, args...) },
		Fault: func(on bool) {
			if on {
				armAuditFault(t, s)
			} else {
				disarmAuditFault(t, s)
			}
		},
		Commit: func(in *changehold.Release) error { return s.releaseStackHolds(ctx, in) },
		CanSave: func(id stack.UpdateID, digest []byte) error {
			return s.inTx(ctx, func(q *db.Queries) error {
				if _, err := readLease(ctx, q, "stk-a", id, digest); err != nil {
					return err
				}
				return checkMutates(ctx, q, "stk-a", id)
			})
		},
	}
}
