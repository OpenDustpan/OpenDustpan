package historyshredsvc_test

import (
	"errors"
	"math"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/historyshredsvc"
	"opendustpan.org/opendustpan/pkg/history"
)

func TestPause(t *testing.T) {
	t.Parallel()

	for failures, want := range map[int]time.Duration{
		0: 5 * time.Minute, 1: 5 * time.Minute, 2: 10 * time.Minute, 3: 20 * time.Minute, 9: 1280 * time.Minute,
		10: 24 * time.Hour, 11: 24 * time.Hour, 1 << 30: 24 * time.Hour,
	} {
		if got := historyshredsvc.Pause(failures); got != want {
			t.Errorf("Pause(%d) = %v, want %v", failures, got, want)
		}
	}
}

func TestShredReasonsRefused(t *testing.T) {
	t.Parallel()

	refused := 0

	for _, reason := range historyshredsvc.Reasons() {
		if !reason.Valid() {
			t.Errorf("%q is not valid", reason)
		}

		if reason.Refused() {
			refused++
		}
	}

	if refused != 6 || len(historyshredsvc.Reasons()) != 12 {
		t.Errorf("%d of %d reasons need a person, want 6 of 12", refused, len(historyshredsvc.Reasons()))
	}

	if other := historyshredsvc.Reason("other"); other.Valid() || other.Refused() {
		t.Error("an unknown reason is valid or refused")
	}
}

// TestShredTargetPause checks the pause and the count of failures after a try,
// for a target with 3 failures in a row and 4 erased blobs.
func TestShredTargetPause(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC)

	tests := []struct {
		name     string
		reason   historyshredsvc.Reason
		erased   int
		started  bool
		next     time.Duration
		failures int
	}{
		{"a failure doubles the pause", historyshredsvc.Unreachable, 4, true, 40 * time.Minute, 4},
		{"a refused delete doubles the pause", historyshredsvc.DeleteRefused, 9, true, 40 * time.Minute, 4},
		{"a time limit with progress starts again", historyshredsvc.TimeLimit, 5, true, 5 * time.Minute, 0},
		{"a time limit with no progress doubles the pause", historyshredsvc.TimeLimit, 4, true, 40 * time.Minute, 4},
		{"a wait before the start keeps the count", historyshredsvc.BackupRunning, 0, false, 5 * time.Minute, 3},
		{"a wait after the start keeps the count", historyshredsvc.RestoreRunning, 4, true, 5 * time.Minute, 3},
		{"the upload window gives its own end", historyshredsvc.UploadWindow, 4, true, 2 * time.Hour, 0},
		{"a missing grant doubles the pause", historyshredsvc.NotAllowed, 0, false, 40 * time.Minute, 4},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			target := historyshredsvc.PendingTarget(history.LiveTarget, at)
			target.Failures = 3
			target.Erased = 4

			f := historyshredsvc.Failure{
				At: at, NextTry: time.Time{}, ID: "rdx-1", Target: history.LiveTarget, Reason: tt.reason,
				TryID: "", Erased: tt.erased, Started: tt.started,
			}
			if tt.started {
				f.TryID = "sht-1"
				target.TryID = "sht-1"
			}

			if tt.reason == historyshredsvc.UploadWindow {
				f.NextTry = at.Add(2 * time.Hour)
			}

			got, audited, err := historyshredsvc.FailTry(target, f)
			if err != nil || !audited {
				t.Fatalf("FailTry() = %t, %v, want an entry", audited, err)
			}

			if !got.NextTryAt.Equal(at.Add(tt.next)) || got.Failures != tt.failures {
				t.Errorf("next try after %v with %d failures, want %v and %d", got.NextTryAt.Sub(at), got.Failures,
					tt.next, tt.failures)
			}
		})
	}
}

// TestShredTargetStartAfterFailures checks that a server that stops during a
// try leaves the pause of one more failure.
func TestShredTargetStartAfterFailures(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC)
	target := historyshredsvc.PendingTarget(history.LiveTarget, at)
	target.Failures = 3

	got, _, err := historyshredsvc.StartTry(target, at, "")
	if err != nil || !got.NextTryAt.Equal(at.Add(40*time.Minute)) || got.Failures != 3 {
		t.Errorf("StartTry() = %+v, %v, want the next try after 40 minutes and 3 failures", got, err)
	}

	got.State = history.ShredDone
	if _, _, err := historyshredsvc.StartTry(got, at, ""); !errors.Is(err, historyshredsvc.ErrDone) {
		t.Errorf("StartTry() of a done target = %v, want ErrDone", err)
	}
}

// TestShredTargetLargeCounts starts and fails a try on a target with the
// largest counts that a restored row can hold.
func TestShredTargetLargeCounts(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC)
	target := historyshredsvc.PendingTarget(history.LiveTarget, at)
	target.Attempts = math.MaxInt
	target.Failures = math.MaxInt

	started, try, err := historyshredsvc.StartTry(target, at, "")
	if err != nil || started.Attempts < 1 || !started.NextTryAt.Equal(at.Add(historyshredsvc.MaxPause)) {
		t.Fatalf("StartTry() = %+v, %v, want the longest pause and a positive count", started, err)
	}

	failed, _, err := historyshredsvc.FailTry(started, historyshredsvc.Failure{
		At: at, NextTry: time.Time{}, ID: "rdx-1", Target: history.LiveTarget, Reason: historyshredsvc.Unreachable,
		TryID: try.ID, Erased: 0, Started: true,
	})
	if err != nil || failed.Failures < 1 || !failed.NextTryAt.Equal(at.Add(historyshredsvc.MaxPause)) {
		t.Errorf("FailTry() = %+v, %v, want the longest pause and a positive count", failed, err)
	}
}

// TestResultNeedsATry gives the result of a try with no ID to a target that has no
// try. The rules refuse it without the help of Validate, and change nothing.
//
// Removal test: do not compare the ID with the empty text in FinishTry or FailTry.
func TestResultNeedsATry(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC)
	target := historyshredsvc.PendingTarget(history.LiveTarget, at)

	got, changed, err := historyshredsvc.FinishTry(target, "", at)
	if !errors.Is(err, historyshredsvc.ErrSuperseded) || changed || got != target {
		t.Errorf("FinishTry() with no try = %+v, %t, %v, want ErrSuperseded and no change", got, changed, err)
	}

	got, changed, err = historyshredsvc.FailTry(target, historyshredsvc.Failure{
		At: at, NextTry: time.Time{}, ID: "rdx-1", Target: history.LiveTarget, Reason: historyshredsvc.Unreachable,
		TryID: "", Erased: 0, Started: true,
	})
	if !errors.Is(err, historyshredsvc.ErrSuperseded) || changed || got != target {
		t.Errorf("FailTry() with no try = %+v, %t, %v, want ErrSuperseded and no change", got, changed, err)
	}
}
