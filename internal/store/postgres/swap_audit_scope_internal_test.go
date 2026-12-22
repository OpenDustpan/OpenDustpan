package postgres

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// errOtherFailure is a failure of a swap attempt that is not a held lock.
var errOtherFailure = errors.New("other failure")

// TestSwapWaitLetsServerAuditWritesRun proves that a restore swap that waits
// for a long snapshot read does not stop the writes of the audit scope of the
// installation. Each start of an instance and each audited change of the
// installation makes such a write. The snapshot stays open until all the
// writes end, so a swap that keeps the lock of the scope while it waits makes
// the first write fail at the statement timeout of the server.
func TestSwapWaitLetsServerAuditWritesRun(t *testing.T) {
	t.Parallel()

	s, staged := StageWaitingSwapForTest(t, slog.New(slog.DiscardHandler))
	ctx := t.Context()
	before := swapAuditCount(ctx, t, s)
	done := make(chan error, 1)

	const writes = 5

	at := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)

	HoldSwapForTest(ctx, t, s, func(wait func()) {
		go func() {
			_, err := s.ApplyRestoreArea(ctx, staged.Swap, staged.Area, backup.PlainSwap(false))
			done <- err
		}()

		for i := range writes {
			// The swap is in the lock queue, inside the transaction that
			// holds the lock of the scope.
			wait()

			if _, err := s.AppendServer(ctx, storetest.ServerChange(at, "installation")); err != nil {
				t.Errorf("audit write %d while the swap waits: %v", i, err)

				return
			}
		}

		if got := swapAuditCount(ctx, t, s); got != before+writes {
			t.Errorf("audit entries while the swap waits = %d, want %d", got, before+writes)
		}

		checkNoSwapStep(ctx, t, s, staged)
	})

	if err := <-done; err != nil {
		t.Fatalf("swap after the long read: %v", err)
	}

	op := mustGetOperation(ctx, t, s.DurableOperationsPort(), staged.Swap.Operation)
	if _, ok := op.Step(backup.RestoreStepSwap); !ok {
		t.Fatal("the swap recorded no step after the long read")
	}
}

// TestRetrySwapLock proves which results end the attempts, and which error the
// swap reports when the context ends before and after it got the lock.
func TestRetrySwapLock(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		// results are the results of the attempts. The last one repeats.
		results  []error
		locked   bool
		timeout  time.Duration
		want     error
		attempts int
	}{
		{"lock at the third attempt", []error{errSwapLockHeld, errSwapLockHeld, nil}, true, time.Hour, nil, 3},
		{"other failure", []error{errOtherFailure}, false, time.Hour, errOtherFailure, 1},
		{"other failure after a wait", []error{errSwapLockHeld, errOtherFailure}, true, time.Hour, errOtherFailure, 2},
		{"end of the context", []error{errSwapLockHeld}, false, 10 * time.Millisecond, context.DeadlineExceeded, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), tc.timeout)
				defer cancel()

				attempts := 0
				wait := &swapWait{logger: nil, holder: nil, locked: false}

				err := retrySwapLock(ctx, wait, func() error {
					result := tc.results[min(attempts, len(tc.results)-1)]
					attempts++
					wait.locked = tc.locked && !errors.Is(result, errSwapLockHeld)

					return result
				})
				if !errors.Is(err, tc.want) || attempts != tc.attempts {
					t.Fatalf("%d attempts, err %v, want %d attempts, err %v", attempts, err, tc.attempts, tc.want)
				}
			})
		})
	}
}

// TestRetrySwapLockKeepsTheErrorOfTheSwap proves that a context that ends after
// the swap got the lock does not blame the snapshot read.
func TestRetrySwapLockKeepsTheErrorOfTheSwap(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	wait := &swapWait{logger: nil, holder: nil, locked: false}
	attempts := 0

	err := retrySwapLock(ctx, wait, func() error {
		attempts++
		if attempts == 1 {
			return errSwapLockHeld
		}

		wait.locked = true

		cancel()

		return errOtherFailure
	})
	if !errors.Is(err, errOtherFailure) || errors.Is(err, context.Canceled) {
		t.Fatalf("error of a swap that got the lock = %v, want %v only", err, errOtherFailure)
	}
}
