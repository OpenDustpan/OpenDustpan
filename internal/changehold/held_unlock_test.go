package changehold_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func TestHeldUnlockUsesStoredJobs(t *testing.T) {
	t.Parallel()
	var open, second, live, ended, wrong changehold.Row
	open.Hold, second.Hold, live.Hold, ended.Hold, wrong.Hold = opened(), opened(), running(), released(), opened()
	second.Hold.Job, wrong.Hold.UnitID = "job-b", "unit-2"
	live.Lease = changehold.Lease{Token: token, Until: at(6)}
	one := []string{jobA}
	for _, tc := range []struct {
		name   string
		holder string
		job    string
		jobs   []string
		rows   []changehold.Row
		want   changehold.UnlockAction
		err    error
	}{
		{"unlocked", "", "", one, []changehold.Row{open}, changehold.ReleaseHolds, nil},
		{"matching lock", "runner", jobA, one, []changehold.Row{open}, changehold.ReleaseHolds, nil},
		{"no observed jobs", "runner", jobA, nil, []changehold.Row{open}, changehold.NoUnlock, changehold.ErrInvalidRelease},
		{"no lock or jobs", "", "", nil, []changehold.Row{open}, changehold.NoUnlock, changehold.ErrInvalidRelease},
		{"name is no proof", jobA, "", nil, []changehold.Row{open}, changehold.RemoveOtherLock, nil},
		{"unrelated job", "runner", "job-c", nil, []changehold.Row{open}, changehold.RemoveOtherLock, nil},
		{"unseen hold owns lock", "runner", "job-b", one, []changehold.Row{open, second}, changehold.NoUnlock, changehold.ErrChanged},
		{"stale set", "runner", "job-c", one, []changehold.Row{open, second}, changehold.NoUnlock, changehold.ErrChanged},
		{"damaged later row", "runner", "job-c", nil, []changehold.Row{open, wrong}, changehold.NoUnlock, changehold.ErrInvalid},
		{"live job", "runner", "job-c", nil, []changehold.Row{open, live}, changehold.NoUnlock, changehold.ErrJobRuns},
		{"no open hold", "runner", "job-c", nil, []changehold.Row{ended}, changehold.NoUnlock, changehold.ErrNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var w workspace.Workspace
			w.ID, w.Lock.Holder, w.Lock.JobID = "unit-1", tc.holder, tc.job
			req := changehold.ReleaseRequest{Jobs: tc.jobs, Reason: "checked the remote state"}
			got, err := req.CheckHeldUnlock(&w, tc.rows, at(5))
			if !errors.Is(err, tc.err) || got != tc.want {
				t.Fatalf("got %d, %v, want %d, %v", got, err, tc.want, tc.err)
			}
		})
	}
}
