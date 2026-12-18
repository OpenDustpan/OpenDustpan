package postgres_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/backup"
)

const swapWarning = "Restore has waited 500 ms for the swap lock. A backup can hold this lock."

// Observe the warning while PostgreSQL holds the swap in the lock queue.
// TestSwapWaitThreshold checks the exact boundary with a virtual clock.
func TestSwapWaitLogsOnce(t *testing.T) {
	t.Parallel()

	logs := make(postgres.SwapLogForTest, 4)
	s, staged := postgres.StageWaitingSwapForTest(t, slog.New(logs))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	done := make(chan error, 1)
	postgres.HoldSwapForTest(ctx, t, s, func(wait func()) {
		go func() {
			_, applyErr := s.ApplyRestoreArea(ctx, staged.Swap, staged.Area, backup.PlainSwap(true))
			done <- applyErr
		}()
		wait()

		checkSwapWarning(ctx, t, logs)

		// The swap must still wait after the warning.
		wait()
		op, err := s.DurableOperationsPort().Get(ctx, staged.Swap.Operation)
		if err != nil {
			t.Fatalf("read waiting operation: %v", err)
		}
		if _, ok := op.Step(backup.RestoreStepSwap); ok {
			t.Fatal("swap recorded during snapshot")
		}
	})
	if err := <-done; err != nil {
		t.Fatalf("apply: %v", err)
	}

	op, err := s.DurableOperationsPort().Get(ctx, staged.Swap.Operation)
	if err != nil {
		t.Fatalf("read applied operation: %v", err)
	}
	if _, ok := op.Step(backup.RestoreStepSwap); !ok {
		t.Fatal("missing swap step")
	}
	if len(logs) != 0 {
		t.Fatal("extra log during swap")
	}
}

func checkSwapWarning(ctx context.Context, t *testing.T, logs postgres.SwapLogForTest) {
	t.Helper()

	bound, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	select {
	case record := <-logs:
		if record.Level != slog.LevelWarn || record.Message != swapWarning || record.NumAttrs() != 0 {
			t.Fatal("unexpected swap warning content")
		}
	case <-bound.Done():
		t.Fatal("no warning while the snapshot holds the swap lock")
	}
}
