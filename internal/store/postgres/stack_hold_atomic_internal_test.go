package postgres

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/storetest"
	"opendustpan.org/opendustpan/pkg/stack"
)

func TestIdleStackHoldCommit(t *testing.T) {
	t.Parallel()
	s := openChangeOrderStore(t)
	ctx := t.Context()
	storetest.CheckIdleStackCommit(t, s, storetest.IdleStackFixture{
		Seed: func(stmt string, args ...any) { coExec(t, s, stmt, args...) },
		Fault: func(on bool) {
			if on {
				armHousekeepingAuditFault(t, s)
			} else {
				disarmHousekeepingAuditFault(t, s)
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

// A writer that took the stack lock first can still be invisible to a plain
// read. The release must wait and read the running update after the commit.
func TestStackReleaseWaitsForUpdateStart(t *testing.T) {
	t.Parallel()
	s := openChangeOrderStore(t)
	ctx := t.Context()
	in := storetest.SeedIdleStack(t, func(stmt string, args ...any) { coExec(t, s, stmt, args...) })

	write := beginWrite(ctx, t, s)
	if _, err := write.Exec(ctx, "SELECT id FROM stacks WHERE id = 'stk-a' FOR NO KEY UPDATE"); err != nil {
		t.Fatal(err)
	}
	_, err := write.Exec(
		ctx,
		"UPDATE updates SET status = 'running', ended_at_ms = 0 WHERE id = 'up-1'",
	)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.releaseIdleStackHolds(ctx, in) }()
	for !BlocksASession(t, write) {
		select {
		case err := <-done:
			t.Fatalf("release returned before the stack lock was free: %v", err)
		default:
		}
	}
	if err := write.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, stack.ErrUpdateConflict) {
		t.Fatalf("release missed the writer that just started: %v", err)
	}
}
