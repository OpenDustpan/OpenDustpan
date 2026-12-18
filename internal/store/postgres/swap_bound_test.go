package postgres_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/backup"
)

func TestSwapNonQueueBound(t *testing.T) {
	t.Parallel()

	if postgres.SwapLockTimeoutForTest != 100*time.Millisecond {
		t.Fatalf("swap lock timeout = %v, want 100 ms", postgres.SwapLockTimeoutForTest)
	}

	s, staged := postgres.StageWaitingSwapForTest(t, slog.New(slog.DiscardHandler))
	postgres.CheckSwapReadsForTest(t, s, func(ctx context.Context, s *postgres.Store) error {
		_, err := s.ApplyRestoreArea(ctx, staged.Swap, staged.Area, backup.PlainSwap(false))
		return err
	})
}
