package backup_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/maintenance"
)

// TestRestoreRefusedForAJobIsExplained proves that a restore without force that
// a job stopped names the job and the ways out in its row, answers the stable
// code, and writes one denied entry whose reason names the job. A list that is
// longer than a reason holds is cut in the entry and complete in the row.
func TestRestoreRefusedForAJobIsExplained(t *testing.T) {
	t.Parallel()

	many := make([]string, 40)
	for i := range many {
		many[i] = fmt.Sprintf("job job-%d of opentofu:acme/network (phase apply)", i)
	}

	for _, tc := range []struct {
		name string
		work []string
		full bool
	}{
		{name: "one job", work: many[:1], full: true},
		{name: "more jobs than a reason holds", work: many, full: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			refusal := &maintenance.ActiveWorkError{Work: tc.work, HasJobs: true, Canceled: nil}

			setup := newRestoreServiceSetup(t)
			setup.maint.setEnterErr(fmt.Errorf("enter: %w", refusal))

			id, err := startRestoreOf(t, setup, plainRestore())
			if err != nil {
				t.Fatalf("start: %v", err)
			}

			row := runRestoreOnce(t, setup, id)
			if row.State != backup.RestoreFailed || row.Error != refusal.Error() {
				t.Fatalf("restore = %q (%s), want failed with %q", row.State, row.Error, refusal)
			}

			if row.DevReport == nil || row.DevReport.ErrorCode != backup.CodeActiveWork {
				t.Fatalf("report = %+v, want the code %s", row.DevReport, backup.CodeActiveWork)
			}

			wantRefusedEntry(t, setup.live.devSnapshot().appends, tc.work[0], refusal.Error(), tc.full)
		})
	}
}

// wantRefusedEntry fails unless the last entry of appends is a denial whose
// reason names job. The reason is text when full is set, and a cut text when
// not.
//
//nolint:revive // The flag is the expected outcome of the table.
func wantRefusedEntry(t *testing.T, appends []audit.Entry, job, text string, full bool) {
	t.Helper()

	if len(appends) == 0 {
		t.Fatal("the refused restore wrote no entry")
	}

	last := appends[len(appends)-1]
	if last.Outcome != audit.OutcomeDenied || !strings.Contains(last.Reason, job) {
		t.Fatalf("end entry = %s, reason %q; want a denial that names the job", last.Outcome, last.Reason)
	}

	if (last.Reason == text) != full || strings.HasSuffix(last.Reason, "...") == full ||
		len([]rune(last.Reason)) > audit.MaxReasonLen {
		t.Fatalf("reason = %q, want the full text = %v inside the limit", last.Reason, full)
	}
}

// TestRestoreInMaintenanceModeNamesTheJobs proves that a restore without force
// that finds maintenance mode on names each job that still runs in its audit
// events.
func TestRestoreInMaintenanceModeNamesTheJobs(t *testing.T) {
	t.Parallel()

	setup := newRestoreServiceSetup(t)
	setup.maint.state = maintenance.StateMaintenance
	setup.maint.left = []string{"job job-1 of opentofu:acme/network (phase apply)"}

	id, err := startRestoreOf(t, setup, plainRestore())
	if err != nil {
		t.Fatalf("start: %v", err)
	}

	if row := runRestoreOnce(t, setup, id); row.State != backup.RestoreSucceeded {
		t.Fatalf("restore = %q (%s), want succeeded", row.State, row.Error)
	}

	if got := jobEvents(t, setup, id); !slices.Equal(got, setup.maint.left) {
		t.Fatalf("events of the jobs = %v, want %v", got, setup.maint.left)
	}
}

// jobEvents returns the names of the jobs in the audit events of the restore.
func jobEvents(t *testing.T, setup *restoreServiceSetup, id backup.RestoreID) []string {
	t.Helper()

	events, err := setup.live.RestoreEvents(t.Context(), id)
	if err != nil {
		t.Fatalf("read the events: %v", err)
	}

	var jobs []string

	for _, event := range events {
		if _, name, ok := strings.Cut(event, "the result and the state can be lost of: "); ok {
			jobs = append(jobs, name)
		}
	}

	return jobs
}

// TestForcedRestoreBoundsTheJobEvents proves that a restore with force writes
// one audit event for each job that still ran, and one event with the count of
// the jobs after the first 100.
func TestForcedRestoreBoundsTheJobEvents(t *testing.T) {
	t.Parallel()

	left := make([]string, 103)
	for i := range left {
		left[i] = fmt.Sprintf("job job-%d of opentofu:acme/network (phase apply)", i)
	}

	setup := newRestoreServiceSetup(t)
	setup.maint.left = left

	id, err := startRestoreOf(t, setup, forcedRestore())
	if err != nil {
		t.Fatalf("start: %v", err)
	}

	if row := runRestoreOnce(t, setup, id); row.State != backup.RestoreSucceeded {
		t.Fatalf("restore = %q (%s), want succeeded", row.State, row.Error)
	}

	jobs := jobEvents(t, setup, id)
	if want := append(slices.Clone(left[:100]), "3 more jobs"); !slices.Equal(jobs, want) {
		t.Fatalf("events of the jobs = %d %v, want %d", len(jobs), jobs, len(want))
	}
}
