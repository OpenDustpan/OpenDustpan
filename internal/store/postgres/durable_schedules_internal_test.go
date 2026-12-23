package postgres

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/durable"
)

// intervalSpec is the schedule of the interval cases.
func intervalSpec(interval time.Duration) durable.ScheduleSpec {
	return durable.ScheduleSpec{Name: "sweep", Kind: "sweep", Version: 1, Interval: interval, Input: nil}
}

// ensureInterval ensures the schedule sweep and fails the test on an error.
func ensureInterval(t *testing.T, s *Store, interval time.Duration) durable.EnsuredSchedule {
	t.Helper()

	got, err := s.DurableOperations().EnsureSchedule(t.Context(), intervalSpec(interval), "ins-test")
	if err != nil {
		t.Fatalf("ensure the schedule with %v: %v", interval, err)
	}

	return got
}

// TestSetScheduleIntervalLocksTheRow proves that the interval that an ensure
// compares is the interval that it replaces, also when a binary that does not
// take the lock of the audit scope changes the row at the same time. That
// write holds the row, and the ensure waits for it. The test starts after the
// insert of the ensure, because the insert can wait for such a write too.
//
// Mutation: read the row without FOR UPDATE. The call then compares the
// interval of before the other write, and replaces the new one in silence.
func TestSetScheduleIntervalLocksTheRow(t *testing.T) {
	t.Parallel()

	s, _ := createLockSetup(t, "acme")
	ensureInterval(t, s, time.Hour)

	tx, err := s.pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	t.Cleanup(func() { rollbackTestTx(t, tx) })

	const write = "UPDATE durable_schedules SET interval_ms = $1 WHERE name = 'sweep'"
	if _, err = tx.Exec(t.Context(), write, (3 * time.Hour).Milliseconds()); err != nil {
		t.Fatalf("change the interval as another binary: %v", err)
	}

	type result struct {
		replaced time.Duration
		err      error
	}

	done := make(chan result, 1)

	go func() {
		var got result

		got.err = runServerAuditTx(t.Context(), s.inMinimumTx, func(srv serverAuditTx) error {
			var setErr error

			got.replaced, setErr = setScheduleInterval(t.Context(), srv, db.SetDurableScheduleIntervalParams{
				IntervalMs: time.Hour.Milliseconds(), NowMs: 0, Name: "sweep",
			})

			return setErr
		})
		done <- got
	}()

	const waiting = "SELECT count(*) FROM pg_stat_activity WHERE pg_backend_pid() = ANY(pg_blocking_pids(pid))"

	for blocked := 0; blocked == 0; {
		if err = tx.QueryRow(t.Context(), waiting).Scan(&blocked); err != nil {
			t.Fatalf("count the calls that wait: %v", err)
		}

		select {
		case r := <-done:
			t.Fatalf("the call ended before the other write: %v, %v", r.replaced, r.err)
		case <-time.After(10 * time.Millisecond):
		}
	}

	if err = tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the other write: %v", err)
	}

	r := <-done
	if r.err != nil || r.replaced != 3*time.Hour {
		t.Fatalf("replaced interval after the other write = %v, %v; want 3h", r.replaced, r.err)
	}
}

// TestEnsureScheduleKeepsTheIntervalWithoutItsEntry proves that the change
// and its audit entry are one transaction: when the store cannot write the
// entry, the row keeps its interval.
func TestEnsureScheduleKeepsTheIntervalWithoutItsEntry(t *testing.T) {
	t.Parallel()

	s, _ := createLockSetup(t, "acme")
	ensureInterval(t, s, time.Hour)

	if _, err := s.pool.Exec(t.Context(), "ALTER TABLE audit_entries RENAME TO audit_entries_gone"); err != nil {
		t.Fatalf("take the audit table away: %v", err)
	}

	_, err := s.DurableOperations().EnsureSchedule(t.Context(), intervalSpec(2*time.Hour), "ins-test")
	if err == nil || errors.Is(err, durable.ErrInvalid) {
		t.Fatalf("ensure with no audit table: err = %v, want the error of the store", err)
	}

	got, err := s.DurableOperations().GetSchedule(t.Context(), "sweep")
	if err != nil || got.Interval != time.Hour {
		t.Fatalf("schedule after the failed entry = %+v, %v; want the interval 1h", got, err)
	}
}
