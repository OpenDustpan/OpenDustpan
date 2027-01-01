package backup_test

import (
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
)

// checkEndedJobEntries checks that appends holds one entry of the ended jobs
// with the text want, or none for an empty want.
func checkEndedJobEntries(t *testing.T, appends []audit.Entry, want string) {
	t.Helper()

	var got []string

	for i := range appends {
		if strings.Contains(appends[i].Object, "start a new job") ||
			strings.Contains(appends[i].Object, "starts a new job") {
			got = append(got, appends[i].Object)
		}
	}

	if want == "" && len(got) == 0 {
		return
	}

	if want == "" || len(got) != 1 || !strings.Contains(got[0], want) {
		t.Errorf("audit entries of the ended jobs = %q, want one with %q", got, want)
	}
}

// TestRestoreReportsTheJobs proves that a restore stores what its swap did with
// the jobs, writes one audit entry for ended jobs, and stores nothing for a swap
// that did nothing with them.
func TestRestoreReportsTheJobs(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		jobs backup.JobChanges
		// entry is the text of the audit entry, or empty for no entry.
		entry string
	}{
		{"none", backup.JobChanges{Canceled: 0, Failed: 0, LockedWorkspaces: 0}, ""},
		{
			"one job",
			backup.JobChanges{Canceled: 1, Failed: 0, LockedWorkspaces: 0},
			"ended 1 job of backup",
		},
		{
			"jobs and locks",
			backup.JobChanges{Canceled: 1, Failed: 2, LockedWorkspaces: 2},
			"2 of them as failed: a person starts a new job to make a new plan; workspaces locked by a restore: 2",
		},
		{"an earlier lock only", backup.JobChanges{Canceled: 0, Failed: 0, LockedWorkspaces: 1}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			setup := newRestoreServiceSetupWith(t, func(*backup.RestoreConfig) {})
			setup.live.dev.jobs = tc.jobs

			id, err := startRestoreOf(t, setup, plainRestore())
			if err != nil {
				t.Fatalf("start: %v", err)
			}

			row := waitRestoreEnd(t, setup.regs, id)
			if row.State != backup.RestoreSucceeded || row.DevReport == nil {
				t.Fatalf("restore = %q %+v, want succeeded with a report", row.State, row.DevReport)
			}

			checkJobReport(t, row, tc.jobs)

			setup.live.mu.Lock()
			appends := slices.Clone(setup.live.dev.appends)
			setup.live.mu.Unlock()

			checkEndedJobEntries(t, appends, tc.entry)
		})
	}
}

func checkJobReport(t *testing.T, row backup.RestoreRecord, want backup.JobChanges) {
	t.Helper()

	switch got := row.DevReport.Jobs; {
	case want.Empty() && got != nil:
		t.Fatalf("report = %+v, want no jobs", *got)
	case !want.Empty() && (got == nil || *got != want):
		t.Fatalf("report = %+v, want %+v", got, want)
	default:
	}
}

// TestRestoreFailedAfterItsSwapReportsTheJobs proves that a restore that fails
// after its swap reports the jobs too: its data is live, so an operator must
// see the changes that it cut.
func TestRestoreFailedAfterItsSwapReportsTheJobs(t *testing.T) {
	t.Parallel()

	setup := newRestoreServiceSetupAt(t, newLeaseClock())
	id := backup.MintRestoreID()
	want := backup.JobChanges{Canceled: 0, Failed: 1, LockedWorkspaces: 1}
	setup.live.dev.jobs = want
	setup.live.cleanupErr = backup.ErrRestoreBusy

	if err := setup.service.Start(t.Context(), id, startRequestOf(setup.id)); err != nil {
		t.Fatalf("start restore: %v", err)
	}

	waitCleanupTicks(t, setup, id)

	if err := runRestoreTick(t.Context(), t, setup); err != nil {
		t.Fatalf("last tick: %v, want the end of the restore", err)
	}

	row, err := setup.live.GetRestore(t.Context(), id)
	if err != nil || row.State != backup.RestoreFailed || row.DevReport == nil {
		t.Fatalf("restore: state %q, report %+v, error %v; want failed with a report", row.State, row.DevReport, err)
	}

	checkJobReport(t, row, want)
}
