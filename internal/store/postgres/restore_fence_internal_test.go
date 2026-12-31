package postgres

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/pkg/backup"
)

// raiseFailoverVersion raises each failover version by 10 in an open
// transaction, and returns the function that commits it.
func raiseFailoverVersion(t *testing.T, s *Store) func() {
	t.Helper()

	ctx := t.Context()

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	t.Cleanup(func() {
		rbErr := tx.Rollback(context.WithoutCancel(ctx))
		if rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
			t.Errorf("roll back: %v", rbErr)
		}
	})

	if _, err := tx.Exec(ctx, "UPDATE namespaces SET failover_version = failover_version + 10"); err != nil {
		t.Fatalf("raise the failover version: %v", err)
	}

	return func() {
		t.Helper()

		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the new failover version: %v", err)
		}
	}
}

// TestSwapWaitsForAChangeOfAFailoverVersion proves that a swap reads the live
// failover versions after a write in progress that raises one, and not before
// it. A swap that reads first gives a version that the write already gave.
func TestSwapWaitsForAChangeOfAFailoverVersion(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		keepAccess bool
	}{
		{"replace access", false},
		{"keep access", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s, staged := StageWaitingSwapForTest(t, slog.New(slog.DiscardHandler))
			ctx := t.Context()

			commit := raiseFailoverVersion(t, s)
			done := make(chan error, 1)

			// The end of the swap ends the wait below, so a swap that does not
			// wait for the write fails the test at once.
			waiting, swapEnded := context.WithCancel(ctx)
			defer swapEnded()

			go func() {
				defer swapEnded()

				_, applyErr := s.ApplyRestoreArea(ctx, staged.Swap, staged.Area, backup.PlainSwap(tc.keepAccess))
				done <- applyErr
			}()

			waitForSwap(waiting, t, s.pool, ".namespaces IN SHARE MODE", "LOCK TABLE")

			commit()

			if err := <-done; err != nil {
				t.Fatalf("apply restore area: %v", err)
			}

			got, err := s.GetNamespace(ctx, newLockNamespace().Name)
			if err != nil {
				t.Fatalf("get namespace: %v", err)
			}

			if want := newLockNamespace().FailoverVersion + 11; got.FailoverVersion != want {
				t.Fatalf("failover version after the restore = %d, want %d", got.FailoverVersion, want)
			}
		})
	}
}
