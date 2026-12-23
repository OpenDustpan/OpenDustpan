package sqlite

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
)

// TestEnsureScheduleKeepsTheIntervalWithoutItsEntry proves that the change
// and its audit entry are one transaction: when the store cannot write the
// entry, the call fails and the row keeps its interval.
func TestEnsureScheduleKeepsTheIntervalWithoutItsEntry(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)
	ops := s.DurableOperations()
	spec := durable.ScheduleSpec{Name: "sweep", Kind: "sweep", Version: 1, Interval: time.Hour, Input: nil}

	if _, err := ops.EnsureSchedule(t.Context(), spec, "ins-test"); err != nil {
		t.Fatalf("ensure the schedule: %v", err)
	}

	if _, err := s.conn.ExecContext(t.Context(), "ALTER TABLE audit_entries RENAME TO audit_entries_gone"); err != nil {
		t.Fatalf("take the audit table away: %v", err)
	}

	changed := spec
	changed.Interval = 2 * time.Hour

	_, err := ops.EnsureSchedule(t.Context(), changed, "ins-test")
	if err == nil || errors.Is(err, durable.ErrInvalid) {
		t.Fatalf("ensure with no audit table: err = %v, want the error of the store", err)
	}

	got, err := ops.GetSchedule(t.Context(), "sweep")
	if err != nil || got.Interval != time.Hour {
		t.Fatalf("schedule after the failed entry = %+v, %v; want the interval 1h", got, err)
	}
}
