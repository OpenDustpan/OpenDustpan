package jobstore_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/historyshredsvc"
	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/history"
)

// TestCheckTargetRow checks that no hostile value of a shred target of a
// redaction of a backup passes, as if the database had no constraint.
func TestCheckTargetRow(t *testing.T) {
	t.Parallel()

	valid := jobstore.RedactionTargetRow{
		Ordinal:     1,
		Ref:         "dir:/backups",
		State:       "done",
		DoneAtMs:    5,
		Attempts:    2,
		LastTryAtMs: 4, NextTryAtMs: 0, Reason: "", Failures: 0, ErasedCount: 0, TryID: "",
	}

	cases := []struct {
		change func(r *jobstore.RedactionTargetRow)
		name   string
		kind   string
		ok     bool
	}{
		{name: "a backup target", change: func(*jobstore.RedactionTargetRow) {}, kind: "backup", ok: true},
		{
			name: "the live store", change: func(r *jobstore.RedactionTargetRow) { r.Ref = history.LiveTarget },
			kind: "live", ok: true,
		},
		{
			name:   "a backup target of the kind live",
			change: func(*jobstore.RedactionTargetRow) {},
			kind:   "live",
			ok:     false,
		},
		{
			name: "the live store of the kind backup", kind: "backup", ok: false,
			change: func(r *jobstore.RedactionTargetRow) { r.Ref = history.LiveTarget },
		},
		{
			name: "an unknown state", change: func(r *jobstore.RedactionTargetRow) { r.State = "lost" },
			kind: "backup", ok: false,
		},
		{name: "no name", change: func(r *jobstore.RedactionTargetRow) { r.Ref = "" }, kind: "backup", ok: false},
		{
			name: "a carriage return", change: func(r *jobstore.RedactionTargetRow) { r.Ref = "dir:/a\rb" },
			kind: "backup", ok: false,
		},
		{
			name: "a line feed", change: func(r *jobstore.RedactionTargetRow) { r.Ref = "dir:/a\nb" },
			kind: "backup", ok: false,
		},
		{
			name: "a NUL", change: func(r *jobstore.RedactionTargetRow) { r.Ref = "dir:/a\x00b" },
			kind: "backup", ok: false,
		},
		{
			name: "a long name", kind: "backup", ok: false,
			change: func(r *jobstore.RedactionTargetRow) {
				r.Ref = strings.Repeat("a", jobstore.MaxRedactionTargetLength+1)
			},
		},
		{
			name: "a negative count", change: func(r *jobstore.RedactionTargetRow) { r.Attempts = -1 },
			kind: "backup", ok: false,
		},
		{
			name: "a negative ordinal", change: func(r *jobstore.RedactionTargetRow) { r.Ordinal = -1 },
			kind: "backup", ok: false,
		},
		{
			name: "a negative failure count", change: func(r *jobstore.RedactionTargetRow) { r.Failures = -1 },
			kind: "backup", ok: false,
		},
		{
			name: "an unknown reason",
			change: func(r *jobstore.RedactionTargetRow) {
				r.State, r.DoneAtMs, r.NextTryAtMs = "pending", 0, 5
				r.Reason = "not-a-reason"
			},
			kind: "backup", ok: false,
		},
	}
	for _, tc := range cases {
		row := valid
		tc.change(&row)

		err := jobstore.CheckTargetRow(row, tc.kind)
		if tc.ok && err != nil || !tc.ok && !errors.Is(err, history.ErrInvalidRedaction) {
			t.Errorf("%s: CheckTargetRow = %v, want valid: %v", tc.name, err, tc.ok)
		}
	}
}

// TestCheckTombstoneTargetRow checks that no hostile value of a shred target
// of a tombstone of a backup passes, as if the database had no constraint.
func TestCheckTombstoneTargetRow(t *testing.T) {
	t.Parallel()

	valid := jobstore.TombstoneTargetRow{
		Ordinal: 1, Ref: "dir:/backups", State: "done", DoneAtMs: 5, Attempts: 2, LastTryAtMs: 4,
		LastError: "no answer",
	}

	cases := []struct {
		change func(r *jobstore.TombstoneTargetRow)
		name   string
		kind   string
		ok     bool
	}{
		{name: "a backup target", change: func(*jobstore.TombstoneTargetRow) {}, kind: "backup", ok: true},
		{
			name: "the live store", change: func(r *jobstore.TombstoneTargetRow) { r.Ref = history.LiveTarget },
			kind: "live", ok: true,
		},
		{
			name:   "a backup target of the kind live",
			change: func(*jobstore.TombstoneTargetRow) {}, kind: "live", ok: false,
		},
		{
			name: "an unknown state", change: func(r *jobstore.TombstoneTargetRow) { r.State = "lost" },
			kind: "backup", ok: false,
		},
		{
			name: "a long error", kind: "backup", ok: false,
			change: func(r *jobstore.TombstoneTargetRow) {
				r.LastError = strings.Repeat("a", jobstore.MaxShredErrorLength+1)
			},
		},
		{
			name: "a negative count", change: func(r *jobstore.TombstoneTargetRow) { r.Attempts = -1 },
			kind: "backup", ok: false,
		},
		{
			name: "no name", change: func(r *jobstore.TombstoneTargetRow) { r.Ref = "" },
			kind: "backup", ok: false,
		},
	}
	for _, tc := range cases {
		row := valid
		tc.change(&row)

		err := jobstore.CheckTombstoneTargetRow(row, tc.kind)
		if tc.ok && err != nil || !tc.ok && !errors.Is(err, history.ErrInvalidRedaction) {
			t.Errorf("%s: CheckTombstoneTargetRow = %v, want valid: %v", tc.name, err, tc.ok)
		}
	}
}

// TestCheckShredFailure checks that a store refuses the failure of a try that
// historyshredsvc.Failure.Validate refuses.
func TestCheckShredFailure(t *testing.T) {
	t.Parallel()

	f := historyshredsvc.Failure{
		At: time.Unix(
			1,
			0,
		),
		ID:      "rdx-1",
		Target:  "dir:/a",
		Reason:  historyshredsvc.Unreachable,
		NextTry: time.Time{},
		TryID:   "",
		Erased:  0,
		Started: false,
	}
	if err := jobstore.CheckShredFailure(f); err != nil {
		t.Errorf("a valid failure = %v, want no error", err)
	}

	f.Reason = "not-a-reason"
	if err := jobstore.CheckShredFailure(f); !errors.Is(err, history.ErrInvalidRedaction) {
		t.Errorf("an unknown reason = %v, want ErrInvalidRedaction", err)
	}

	f.Reason, f.At = historyshredsvc.Unreachable, time.Time{}
	if err := jobstore.CheckShredFailure(f); !errors.Is(err, history.ErrInvalidRedaction) {
		t.Errorf("no time = %v, want ErrInvalidRedaction", err)
	}

	f.At, f.Started, f.TryID = time.Unix(1, 0), true, ""
	if err := jobstore.CheckShredFailure(f); !errors.Is(err, history.ErrInvalidRedaction) {
		t.Errorf("a started try with no ID = %v, want ErrInvalidRedaction", err)
	}
}
