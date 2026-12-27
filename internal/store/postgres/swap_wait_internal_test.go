package postgres

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// StageWaitingSwapForTest claims a restore, stages its export and marks it as applying.
func StageWaitingSwapForTest(t *testing.T, logger *slog.Logger) (*Store, storetest.StagedArea) {
	t.Helper()

	s, err := Open(t.Context(), membershipURL(t), WithLogger(logger))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(s.Close)
	if err := s.CreateNamespace(t.Context(), newLockNamespace()); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	staged := storetest.StageRestoreArea(t, s)
	pre := staged.Swap
	pre.Step = backup.RestoreStepPreBackup
	if err := s.MarkRestoreApplying(t.Context(), pre, staged.ID, "bkp-pre", nil); err != nil {
		t.Fatalf("mark applying: %v", err)
	}

	return s, staged
}

func TestSwapWaitThreshold(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		logs := make(SwapLogForTest, 4)
		logger := slog.New(logs)
		short := newHolderWait(t.Context(), logger)
		<-time.NewTimer(500*time.Millisecond - time.Nanosecond).C
		short.stop()
		<-time.NewTimer(time.Second).C
		synctest.Wait()
		if len(logs) != 0 {
			t.Fatal("warning after a short wait")
		}

		for range 2 {
			checkHolderWarning(t, logger, logs)
		}
	})
}

func checkHolderWarning(t *testing.T, logger *slog.Logger, logs SwapLogForTest) {
	t.Helper()

	wait := newHolderWait(t.Context(), logger)
	<-time.NewTimer(500*time.Millisecond - time.Nanosecond).C
	synctest.Wait()
	if len(logs) != 0 {
		t.Fatal("warning before 500 ms")
	}

	<-time.NewTimer(time.Nanosecond).C
	synctest.Wait()
	if len(logs) != 1 {
		t.Fatal("want one warning at 500 ms")
	}
	record := <-logs
	if record.Level != slog.LevelWarn || record.Time.Sub(wait.start) != 500*time.Millisecond {
		t.Fatal("want a warning exactly 500 ms after the wait starts")
	}
	<-time.NewTimer(10 * time.Second).C
	wait.stop()
	if len(logs) != 0 {
		t.Fatal("repeated warning")
	}
}

func checkNoSwapStep(ctx context.Context, t *testing.T, s *Store, staged storetest.StagedArea) {
	t.Helper()

	op := mustGetOperation(ctx, t, s.DurableOperationsPort(), staged.Swap.Operation)
	if _, ok := op.Step(backup.RestoreStepSwap); ok {
		t.Fatal("unexpected swap step")
	}
}

type failedSwapCatalog struct{ dbRunner }

func (failedSwapCatalog) QueryRow(context.Context, string, ...any) pgx.Row { return failRow{} }

func TestSwapWaitRefusals(t *testing.T) {
	t.Parallel()

	logs := make(SwapLogForTest, 4)
	s, staged := StageWaitingSwapForTest(t, slog.New(logs))
	before := swapAuditCount(t.Context(), t, s)
	catalog := s.reads.inner

	stale := staged.Swap
	stale.Token++
	foreign := staged.Area
	foreign.Restore = backup.MintRestoreID()
	malformed := staged.Area
	malformed.Restore = "bad\r\nrestore"

	for _, tc := range []struct {
		name  string
		fence durable.StepFence
		area  backup.StagingArea
		want  error
	}{
		{name: "stale claim", fence: stale, area: staged.Area, want: durable.ErrClaimLost},
		{name: "another restore", fence: staged.Swap, area: foreign, want: durable.ErrClaimLost},
		{name: "malformed restore", fence: staged.Swap, area: malformed, want: backup.ErrInvalidRestoreID},
		{name: "catalog read", fence: staged.Swap, area: staged.Area, want: errNoQuery},
	} {
		if errors.Is(tc.want, errNoQuery) {
			s.reads.inner = failedSwapCatalog{dbRunner: catalog}
		}
		kept, err := s.ApplyRestoreArea(t.Context(), tc.fence, tc.area, backup.PlainSwap(false))
		s.reads.inner = catalog
		if !errors.Is(err, tc.want) || kept.ExpiredUpdateLeases != 0 {
			t.Fatalf("%s: wrong error or result", tc.name)
		}
		checkNoSwapStep(t.Context(), t, s, staged)
		if got := readFailoverVersion(t.Context(), s); got.err != nil || got.version != 1 {
			t.Fatalf("%s: live namespace changed or unavailable", tc.name)
		}
		if len(logs) != 0 || swapAuditCount(t.Context(), t, s) != before {
			t.Fatalf("%s: unexpected log or audit write", tc.name)
		}
	}
}

func swapAuditCount(ctx context.Context, t *testing.T, s *Store) int {
	t.Helper()

	var count int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM audit_entries").Scan(&count); err != nil {
		t.Fatalf("count audit entries: %v", err)
	}
	return count
}

// SwapLogForTest captures log records without blocking the swap.
type SwapLogForTest chan slog.Record

func (l SwapLogForTest) Enabled(context.Context, slog.Level) bool { return true }
func (l SwapLogForTest) WithAttrs([]slog.Attr) slog.Handler       { return l }
func (l SwapLogForTest) WithGroup(string) slog.Handler            { return l }
func (l SwapLogForTest) Handle(_ context.Context, r slog.Record) error {
	select {
	case l <- r.Clone():
	default:
	}
	return nil
}

// HoldSwapForTest holds a snapshot and lets the test observe the lock queue.
func HoldSwapForTest(ctx context.Context, t *testing.T, s *Store, fn func(wait func())) {
	t.Helper()
	live := liveSchema(ctx, t, s)
	err := s.inSnapshotTx(ctx, func(*db.Queries) error {
		fn(func() { waitForSwap(ctx, t, s.pool, live, "LOCK TABLE") })
		return nil
	})
	if err != nil {
		t.Fatalf("hold snapshot: %v", err)
	}
}

// SwapLockTimeoutForTest is the timeout of one lock attempt.
const SwapLockTimeoutForTest = swapLockTimeout

// CheckSwapReadsForTest runs the shared read bound against a fenced swap.
func CheckSwapReadsForTest(t *testing.T, s *Store, apply func(context.Context, *Store) error) {
	t.Helper()
	checkSwapDoesNotQueueReads(t, s, liveSchema(t.Context(), t, s), swapPath{name: "fenced restore", apply: apply})
}

func TestSwapWaitCancellation(t *testing.T) {
	t.Parallel()

	s, staged := StageWaitingSwapForTest(t, slog.New(slog.DiscardHandler))
	before := swapAuditCount(t.Context(), t, s)
	ctx := t.Context()
	HoldSwapForTest(ctx, t, s, func(wait func()) {
		apply, cancel := context.WithCancel(ctx)
		defer cancel()

		done := make(chan error, 1)
		go func() {
			_, applyErr := s.ApplyRestoreArea(apply, staged.Swap, staged.Area, backup.PlainSwap(false))
			done <- applyErr
		}()
		wait()
		cancel()

		// The deadline must be independent of the canceled apply context.
		bound, stop := context.WithTimeout(ctx, 3*time.Second)
		defer stop()

		select {
		case applyErr := <-done:
			if !errors.Is(applyErr, context.Canceled) {
				t.Fatal("want a canceled swap")
			}
		case <-bound.Done():
			t.Fatal("swap still waiting after cancellation")
		}
	})
	checkNoSwapStep(t.Context(), t, s, staged)
	if swapAuditCount(t.Context(), t, s) != before {
		t.Fatal("canceled swap wrote audit data")
	}
}
