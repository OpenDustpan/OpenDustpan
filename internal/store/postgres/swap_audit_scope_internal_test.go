package postgres

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/internal/stucktest"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/maintenance"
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

// TestSwapRefusesAChangeBetweenTwoAttempts proves that an attempt that gets
// the lock checks the claim, the cancel and the maintenance mode again. The
// change commits while the snapshot read is open, after one attempt and before
// a later one.
func TestSwapRefusesAChangeBetweenTwoAttempts(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		change func(ctx context.Context, t *testing.T, s *Store, held durable.Operation)
		want   error
	}{
		{name: "a new holder", want: durable.ErrClaimLost, change: takeOverSwap},
		{name: "a cancel", want: durable.ErrCanceled, change: cancelSwap},
		{name: "an expired claim", want: durable.ErrClaimLost, change: expireSwapClaim},
		{name: "maintenance mode left", want: maintenance.ErrStateChanged, change: leaveMaintenanceMode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			s, staged := StageWaitingSwapForTest(t, slog.New(slog.DiscardHandler))
			before := swapAuditCount(ctx, t, s)
			held := mustGetOperation(ctx, t, s.DurableOperationsPort(), staged.Swap.Operation)
			done := make(chan error, 1)

			HoldSwapForTest(ctx, t, s, func(wait func()) {
				go func() {
					_, err := s.ApplyRestoreArea(ctx, staged.Swap, staged.Area, backup.PlainSwap(false))
					done <- err
				}()

				wait()
				tc.change(ctx, t, s, held)
				wait()
			})

			if err := stucktest.Receive(stucktest.Start(t), done, "the end of the swap"); !errors.Is(err, tc.want) {
				t.Fatalf("swap after the change = %v, want %v", err, tc.want)
			}

			checkNoSwapStep(ctx, t, s, staged)

			if got := swapAuditCount(ctx, t, s); got != before {
				t.Fatalf("audit entries after a refused swap = %d, want %d", got, before)
			}

			if got := readFailoverVersion(ctx, s); got.err != nil || got.version != 1 {
				t.Fatalf("failover version after a refused swap = %d, %v; want 1", got.version, got.err)
			}
		})
	}
}

// takeOverSwap gives the restore of held to another instance.
func takeOverSwap(ctx context.Context, t *testing.T, s *Store, held durable.Operation) {
	t.Helper()

	ops := s.DurableOperations()
	if err := ops.Release(ctx, held.Claim); err != nil {
		t.Fatalf("release between two attempts: %v", err)
	}

	req := durable.ClaimRequest{
		Owner: "instance-b", Kinds: []durable.Kind{backup.RestoreOperationKind}, MaxVersions: nil,
		Lease: time.Hour, TakeCanceled: false,
	}

	if _, err := ops.Claim(ctx, req); err != nil {
		t.Fatalf("takeover between two attempts: %v", err)
	}
}

// cancelSwap cancels the restore of held.
func cancelSwap(ctx context.Context, t *testing.T, s *Store, held durable.Operation) {
	t.Helper()

	if err := s.DurableOperations().CancelBefore(ctx, held.ID, backup.RestoreStepSwap); err != nil {
		t.Fatalf("cancel between two attempts: %v", err)
	}
}

// expireSwapClaim moves the end of the claim of held into the past.
func expireSwapClaim(ctx context.Context, t *testing.T, s *Store, held durable.Operation) {
	t.Helper()

	mustExecOne(ctx, t, s, "UPDATE durable_operations SET claim_expires_at_ms = 1 WHERE id = $1", string(held.ID))
}

// leaveMaintenanceMode moves the installation to normal operation.
func leaveMaintenanceMode(ctx context.Context, t *testing.T, s *Store, _ durable.Operation) {
	t.Helper()

	mustExecOne(ctx, t, s, "UPDATE installation SET state = $1 WHERE id = 1", string(maintenance.StateNormal))
}

// mustExecOne runs a statement that must change one row.
func mustExecOne(ctx context.Context, t *testing.T, s *Store, query, arg string) {
	t.Helper()

	tag, err := s.pool.Exec(ctx, query, arg)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("change between two attempts: %d rows, %v; want 1 row", tag.RowsAffected(), err)
	}
}

// TestSwapRetriesOnlyTheLockTimeout proves that a failure of the lock
// statement that is not the lock timeout ends the swap. The test ends the
// session of the swap while it waits for the lock. The snapshot read stays open
// until the swap answers, so a swap that tries again does not answer.
func TestSwapRetriesOnlyTheLockTimeout(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s, staged := StageWaitingSwapForTest(t, slog.New(slog.DiscardHandler))
	done := make(chan error, 1)

	HoldSwapForTest(ctx, t, s, func(wait func()) {
		go func() {
			_, err := s.ApplyRestoreArea(ctx, staged.Swap, staged.Area, backup.PlainSwap(false))
			done <- err
		}()

		// One attempt waits for a short time, so the session can be gone
		// before the test ends it. The test then waits for the next attempt.
		wait()

		for !endWaitingSwap(ctx, t, s) {
			wait()
		}

		answered, err := swapAnswer(ctx, t, s, done)
		if !answered {
			t.Error("the swap tried again after the end of its session, want one error")

			return
		}

		// The gap error hides the driver's text. Its cause must still name the
		// lock statement, and a lost session must not look like a lock timeout.
		gap, ok := errors.AsType[*storeerr.Error](err)
		if !ok || gap == nil || gap.Class() != storeerr.ConnectionFailed || errors.Is(err, errSwapLockHeld) {
			t.Fatalf("swap after the end of its session = %v, want a lost connection", err)
		}

		if !slices.ContainsFunc(gap.Unwrap(), func(cause error) bool {
			return cause != nil && strings.Contains(cause.Error(), "lock restore swap: ")
		}) {
			t.Errorf("swap after the end of its session = %v, want the error of the lock statement", err)
		}
	})

	checkNoSwapStep(ctx, t, s, staged)
}

// swapAnswer returns true and the error that the swap sends on done, or false
// when a session waits for the swap lock first.
func swapAnswer(ctx context.Context, t *testing.T, s *Store, done <-chan error) (bool, error) {
	t.Helper()

	limit := stucktest.Start(t)

	poll := time.NewTicker(pollSwapSessions)
	defer poll.Stop()

	for !limit.Passed() {
		select {
		case err := <-done:
			return true, err
		case <-poll.C:
		}

		var waiting int

		query := "SELECT count(*) FROM pg_stat_activity WHERE datname = current_database()" +
			" AND pid <> pg_backend_pid() AND wait_event_type = 'Lock' AND starts_with(query, 'LOCK TABLE')"
		if err := s.pool.QueryRow(ctx, query).Scan(&waiting); err != nil {
			t.Fatalf("read the sessions of the swap: %v", err)
		}

		if waiting > 0 {
			return false, nil
		}
	}

	t.Fatal("the swap did not answer and did not try again")

	return false, nil
}

// pollSwapSessions is the time between two reads of the sessions. It is below
// the timeout of one lock attempt.
const pollSwapSessions = 10 * time.Millisecond

// endWaitingSwap ends the session that waits for the swap lock, and reports
// whether there was one.
func endWaitingSwap(ctx context.Context, t *testing.T, s *Store) bool {
	t.Helper()

	query := "SELECT count(*) FROM (SELECT pg_terminate_backend(pid) AS ended FROM pg_stat_activity" +
		" WHERE datname = current_database() AND pid <> pg_backend_pid() AND wait_event_type = 'Lock'" +
		" AND starts_with(query, 'LOCK TABLE')) AS sessions WHERE ended"

	var ended int
	if err := s.pool.QueryRow(ctx, query).Scan(&ended); err != nil {
		t.Fatalf("end the session of the swap: %v", err)
	}

	return ended > 0
}
