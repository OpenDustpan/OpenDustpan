package dustpan

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// TestApplyJobs sends jobs straight to the reader of the claim registry. Only a live
// job that holds the workspace and has an apply phase, before or during that phase,
// registers an apply claim.
func TestApplyJobs(t *testing.T) {
	t.Parallel()

	const ws = workspace.ID("ws-1")

	unit := func(tool, id string) identity.Object {
		obj, err := identity.UnitObject(tool, "acme", "web")
		if err != nil {
			t.Fatalf("unit: %v", err)
		}

		return obj.WithUnitID(id)
	}

	with := func(change func(*job.Job)) fakeJobReader {
		j := testPlanJob("job-1", 0)
		j.Spec.Unit = unit("opentofu", "ws-1")
		change(&j)

		return fakeJobReader{jobs: map[job.ID]job.Job{j.ID: j}}
	}

	for _, tc := range []struct {
		name string
		jobs jobClaimReader
		ws   workspace.ID
		want error
	}{
		{"the plan phase of a job that applies", with(func(*job.Job) {}), ws, nil},
		{"the apply phase", with(func(j *job.Job) { j.Current = 1 }), ws, nil},
		{"a job that only plans", with(func(j *job.Job) { j.Phases = j.Phases[:1] }), ws, workspace.ErrClaimNoApply},
		{"a job with no phase", with(func(j *job.Job) { j.Phases = nil }), ws, workspace.ErrClaimNoApply},
		{"a job that ended", with(func(j *job.Job) { j.State = job.StateFailed }), ws, identity.ErrDenied},
		{"an unknown state", with(func(j *job.Job) { j.State = "odd" }), ws, identity.ErrDenied},
		{"another workspace", with(func(*job.Job) {}), "ws-2", identity.ErrDenied},
		{"an empty workspace ID", with(func(j *job.Job) { j.Spec.Unit = unit("opentofu", "") }), "", identity.ErrDenied},
		{"a stack with the same ID", with(func(j *job.Job) { j.Spec.Unit = unit("pulumi", "ws-1") }), ws, identity.ErrDenied},
		{"a missing job", fakeJobReader{jobs: nil}, ws, identity.ErrDenied},
		{"a store that does not answer", failingJobReader{err: errDiskGone}, ws, errDiskGone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := applyJobs{jobs: tc.jobs}.CheckApplyJob(t.Context(), "job-1", tc.ws)
			if !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
				t.Fatalf("CheckApplyJob() = %v, want %v", err, tc.want)
			}

			if errors.Is(tc.want, errDiskGone) && errors.Is(err, identity.ErrDenied) {
				t.Errorf("CheckApplyJob() = %v, want an error that is no denial", err)
			}
		})
	}
}
