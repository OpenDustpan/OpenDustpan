package postgres

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/stucktest"
)

// TestSwapWaitEndsAtTheLock proves that the work of a swap that got the lock is
// no wait: it takes longer than the delay of the warning, and no warning comes.
//
// Mutation: remove the call of end from swapWait.try.
func TestSwapWaitEndsAtTheLock(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		logs := make(SwapLogForTest, 4)
		wait := &swapWait{logger: slog.New(logs), holder: nil, locked: false}

		defer wait.end()

		if err := wait.try(t.Context(), func() error { return nil }); err != nil || !wait.locked {
			t.Fatalf("attempt that gets the lock = %v, locked %t; want nil, true", err, wait.locked)
		}

		<-time.NewTimer(2 * swapWarningDelay).C
		synctest.Wait()

		if len(logs) != 0 {
			t.Fatal("a swap that got the lock at once logged a wait")
		}
	})
}

// TestSwapWaitCountsAFailedAttempt proves that the clock runs on after an
// attempt that did not get the lock.
func TestSwapWaitCountsAFailedAttempt(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		logs := make(SwapLogForTest, 4)
		wait := &swapWait{logger: slog.New(logs), holder: nil, locked: false}

		defer wait.end()

		err := wait.try(t.Context(), func() error { return errSwapLockHeld })
		if !errors.Is(err, errSwapLockHeld) || wait.locked {
			t.Fatalf(
				"attempt that does not get the lock = %v, locked %t; want errSwapLockHeld, false",
				err,
				wait.locked,
			)
		}

		<-time.NewTimer(swapWarningDelay).C
		synctest.Wait()

		if len(logs) != 1 {
			t.Fatalf("%d warnings after a failed attempt, want 1", len(logs))
		}
	})
}

// TestRetrySwapLockBlamesOnlyAHeldLock proves that a context that ends before
// any lock timeout does not blame a snapshot read: no attempt found the lock
// held.
//
// Mutation: remove "held &&" from retrySwapLock.
func TestRetrySwapLockBlamesOnlyAHeldLock(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	wait := &swapWait{logger: nil, holder: nil, locked: false}

	err := retrySwapLock(ctx, wait, func() error {
		cancel()

		return errOtherFailure
	})
	if err == nil || !errors.Is(err, errOtherFailure) || strings.Contains(err.Error(), "snapshot read") {
		t.Fatalf("error of a swap with no lock timeout = %v, want %v only", err, errOtherFailure)
	}
}

// TestLockSwapPutsTheLockTimeoutBack proves that the swap runs with the lock
// timeout from before the attempt, and not with the short one of the attempt.
//
// Mutation: put another value back in lockSwap.
func TestLockSwapPutsTheLockTimeoutBack(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s, _ := StageWaitingSwapForTest(t, slog.New(slog.DiscardHandler))
	live := liveSchema(ctx, t, s)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	defer rollbackRead(ctx, tx)

	const before = "1234ms"

	if _, err := tx.Exec(ctx, "SELECT set_config('lock_timeout', $1, true)", before); err != nil {
		t.Fatalf("set the lock timeout: %v", err)
	}

	if err := lockSwap(ctx, tx, live, &swapWait{logger: nil, holder: nil, locked: false}); err != nil {
		t.Fatalf("lock the swap: %v", err)
	}

	var after string
	if err := tx.QueryRow(ctx, "SELECT current_setting('lock_timeout')").Scan(&after); err != nil {
		t.Fatalf("read the lock timeout: %v", err)
	}

	if after != before {
		t.Fatalf("lock timeout after the lock = %q, want %q", after, before)
	}
}

// endedLockTx ends the context of the swap in the lock statement, before the
// lock timeout.
type endedLockTx struct {
	pgx.Tx

	end context.CancelFunc
}

func (endedLockTx) QueryRow(context.Context, string, ...any) pgx.Row { return scannedRow{} }

func (tx endedLockTx) Exec(ctx context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	if !strings.HasPrefix(sql, "LOCK TABLE") {
		return pgconn.CommandTag{}, nil
	}

	tx.end()

	return pgconn.CommandTag{}, fmt.Errorf("lock: %w", ctx.Err())
}

// scannedRow is a row that scans with no error and sets nothing.
type scannedRow struct{}

func (scannedRow) Scan(...any) error { return nil }

// TestLockSwapNamesTheCauseOfAnEndedWait proves that a context that ends while
// the swap waits for the lock gives the error that names the snapshot read.
//
// Mutation: remove the check of the context from lockSwap.
func TestLockSwapNamesTheCauseOfAnEndedWait(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	err := lockSwap(ctx, endedLockTx{Tx: nil, end: cancel}, "live", &swapWait{logger: nil, holder: nil, locked: false})
	if err == nil || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "a snapshot read") {
		t.Fatalf("error of a wait that ended = %v, want a canceled context and the snapshot read", err)
	}
}

// TestDirectSwapLogsNoWait proves that a swap with no durable holder logs no
// warning, also when it waits longer than the delay of the warning.
//
// Mutation: give the logger to each swap in swapStaging.
func TestDirectSwapLogsNoWait(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	logs := make(SwapLogForTest, 4)
	s, _ := stageOwnExport(t)
	s.logger = slog.New(logs)
	done := make(chan error, 1)

	HoldSwapForTest(ctx, t, s, func(wait func()) {
		go func() { done <- s.ApplyStaging(ctx) }()

		wait()
		<-time.NewTimer(2 * swapWarningDelay).C
		wait()
	})

	if err := stucktest.Receive(stucktest.Start(t), done, "the end of the direct swap"); err != nil {
		t.Fatalf("direct swap after the long read: %v", err)
	}

	for len(logs) > 0 {
		if record := <-logs; strings.Contains(record.Message, "swap lock") {
			t.Fatalf("a swap with no durable holder logged %q", record.Message)
		}
	}
}
