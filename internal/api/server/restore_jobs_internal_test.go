package server

import (
	"encoding/json"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
)

// TestRestoreAnswerCarriesTheJobs proves that the answer of a restore shows the
// counts of the jobs and of the locks, and no object when nothing changed.
func TestRestoreAnswerCarriesTheJobs(t *testing.T) {
	t.Parallel()

	var record backup.RestoreRecord

	if got := restoredJobsOf(record); got != nil {
		t.Fatalf("jobs of a row with no report = %+v, want none", got)
	}

	var report backup.DevStripReport

	record.DevReport = &report
	report.Jobs = &backup.JobChanges{Canceled: 0, Failed: 0, LockedWorkspaces: 0}

	if got := restoredJobsOf(record); got != nil {
		t.Fatalf("jobs of a restore that changed none = %+v, want none", got)
	}

	report.Jobs = &backup.JobChanges{Canceled: 3, Failed: 2, LockedWorkspaces: 1}

	out, err := json.Marshal(restoredJobsOf(record))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	if want := `{"canceled":3,"failed":2,"lockedWorkspaces":1}`; string(out) != want {
		t.Fatalf("jobs = %s, want %s", out, want)
	}
}
