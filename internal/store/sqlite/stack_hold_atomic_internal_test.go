package sqlite

import (
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/internal/store/storetest"
	"opendustpan.org/opendustpan/pkg/stack"
)

func TestIdleStackHoldCommit(t *testing.T) {
	t.Parallel()
	s := openInternalTemplated(t)
	ctx := t.Context()
	storetest.CheckIdleStackCommit(t, s, storetest.IdleStackFixture{
		Seed: func(stmt string, args ...any) { coExec(t, s, stmt, args...) },
		Fault: func(on bool) {
			if on {
				armAuditFault(t, s)
			} else {
				disarmAuditFault(t, s)
			}
		},
		Commit: func(in *changehold.Release) error { return s.releaseIdleStackHolds(ctx, in) },
		CanSave: func(id stack.UpdateID, digest []byte) error {
			return s.inTx(ctx, func(q *db.Queries) error {
				if _, err := readLease(ctx, q, "stk-a", id, digest); err != nil {
					return err
				}
				return checkMutates(ctx, q, "stk-a", id)
			})
		},
	})
}
