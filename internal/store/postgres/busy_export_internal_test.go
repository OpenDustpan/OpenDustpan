package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/stucktest"
)

// SetStateLockWaitForTest sets the bound of the wait of an enter of
// maintenance mode, so that a test does not hold a write for the whole bound.
func SetStateLockWaitForTest(s *Store, wait time.Duration) {
	s.stateLockWait = wait
}

// HoldCheckedWriteForTest starts a write transaction that holds the shared
// write lock until the returned function runs. A test that ends while it holds
// the write releases it.
func HoldCheckedWriteForTest(t *testing.T, s *Store) func() {
	t.Helper()

	ctx := t.Context()

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	if _, err = tx.Exec(ctx, writeLockSQL, writeLockClass); err != nil {
		t.Fatalf("take the shared lock: %v", err)
	}

	var released bool

	release := func() {
		if released {
			return
		}

		released = true

		if err := tx.Rollback(ctx); err != nil && !t.Failed() {
			t.Errorf("release the held write = %v, want nil", err)
		}
	}

	t.Cleanup(release)

	return release
}

// CancelLockWaiterForTest starts a goroutine that waits until a session of
// the database of the store waits for a lock, and cancels the statement of
// that session with pg_cancel_backend. The statement then ends with SQLSTATE
// 57014 (query_canceled), the code of a statement timeout, at once and not
// after the statement timeout of the store. The returned function waits for
// the goroutine and reports its error.
func CancelLockWaiterForTest(t *testing.T, s *Store) func() {
	t.Helper()

	ctx, cancel := stucktest.Start(t).Context()
	done := make(chan error, 1)

	go func() {
		defer cancel()

		done <- cancelOneLockWaiter(ctx, s)
	}()

	return func() {
		t.Helper()

		if err := <-done; err != nil {
			t.Errorf("cancel the lock waiter: %v", err)
		}
	}
}

// cancelOneLockWaiter reads pg_stat_activity until a session of the database
// of the store waits for a lock, and cancels its statement. Each test has a
// database of its own, so the waiter is a session of the test.
func cancelOneLockWaiter(ctx context.Context, s *Store) error {
	const waiter = "SELECT pid FROM pg_stat_activity" +
		" WHERE datname = current_database() AND wait_event_type = 'Lock' AND pid <> pg_backend_pid() LIMIT 1"

	ticker := time.NewTicker(lockWaitPoll)
	defer ticker.Stop()

	for {
		var pid int32

		err := s.pool.QueryRow(ctx, waiter).Scan(&pid)

		switch {
		case err == nil:
			var canceled bool

			cancelErr := s.pool.QueryRow(ctx, "SELECT pg_cancel_backend($1)", pid).Scan(&canceled)
			if cancelErr != nil {
				return fmt.Errorf("cancel session %d: %w", pid, cancelErr)
			}

			if canceled {
				return nil
			}
		case errors.Is(err, pgx.ErrNoRows):
			// No session waits yet: read again after the next tick.
		default:
			return fmt.Errorf("read the lock waiters: %w", err)
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("no session waits for a lock: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}
