package dustpan

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/jobwritestest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// errWritesStoreDown is the error of a job store that does not answer.
var errWritesStoreDown = errors.New("job store down")

// jobOnUnit returns a job with its unit of tool with the ID unitID.
func jobOnUnit(t *testing.T, j jobwritestest.Job[workspace.ID], tool string) job.Job {
	t.Helper()

	obj, err := identity.UnitObject(tool, "acme", "web")
	if err != nil {
		t.Fatalf("unit: %v", err)
	}

	current := 0
	if j.PassedApply {
		current = 1
	}

	stored := testPlanJob(job.ID(j.ID), current)
	stored.Spec.Unit = obj.WithUnitID(j.Holds.String())

	if j.Canceling {
		stored.State = job.StateCanceling
	}

	if j.Ended {
		stored.State = job.StateCanceled
	}

	return stored
}

// TestJobStateWritesConformance runs the suite of the port on the adapter that
// reads the job record.
func TestJobStateWritesConformance(t *testing.T) {
	t.Parallel()

	jobwritestest.RunSuite(t, func(t *testing.T, j jobwritestest.Job[workspace.ID]) jobwritestest.Port[workspace.ID] {
		t.Helper()

		stored := jobOnUnit(t, j, workspace.InventoryTool)

		return jobStateWrites{claims: newJobClaimSubjects(
			fakeJobReader{jobs: map[job.ID]job.Job{stored.ID: stored}}, nil,
		)}
	})
}

// TestJobStateWritesFailClosed proves that the adapter refuses with no job
// store and for a job on the unit of another tool, and that a store fault is
// an error that is not a denial.
func TestJobStateWritesFailClosed(t *testing.T) {
	t.Parallel()

	apply := jobwritestest.Job[workspace.ID]{
		ID: "job-a", Holds: "ws-1", PassedApply: true, Ended: false, Canceling: false,
	}
	onStack := jobOnUnit(t, apply, "pulumi")

	for _, tc := range []struct {
		name   string
		jobs   jobClaimReader
		denied bool
	}{
		{"no job store", nil, true},
		{"the unit of another tool", fakeJobReader{jobs: map[job.ID]job.Job{onStack.ID: onStack}}, true},
		{"a store fault", failingJobReader{err: errWritesStoreDown}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := jobStateWrites{
				claims: newJobClaimSubjects(tc.jobs, nil),
			}.CheckStateWrite(
				t.Context(),
				"job-a",
				"ws-1",
			)
			if err == nil || errors.Is(err, identity.ErrDenied) != tc.denied {
				t.Fatalf("CheckStateWrite() = %v, want an error with denied = %v", err, tc.denied)
			}
		})
	}
}

// TestJobStackWritesConformance runs the suite of the port of the update
// service on the adapter that reads the job record.
func TestJobStackWritesConformance(t *testing.T) {
	t.Parallel()

	jobwritestest.RunSuite(t, func(t *testing.T, j jobwritestest.Job[stack.ID]) jobwritestest.Port[stack.ID] {
		t.Helper()

		stored := jobOnUnit(t, jobwritestest.Job[workspace.ID]{
			ID: j.ID, Holds: workspace.ID(j.Holds), PassedApply: j.PassedApply, Ended: j.Ended, Canceling: j.Canceling,
		}, stack.InventoryTool)

		return jobStackWrites{claims: newJobClaimSubjects(
			fakeJobReader{jobs: map[job.ID]job.Job{stored.ID: stored}}, nil,
		)}
	})
}

// TestJobStackWritesFailClosed proves that the adapter refuses with no job
// store and for a job on a workspace with the same stable ID, and that a store
// fault is an error that is not a denial.
func TestJobStackWritesFailClosed(t *testing.T) {
	t.Parallel()

	apply := jobwritestest.Job[workspace.ID]{
		ID: "job-a", Holds: "same-1", PassedApply: true, Ended: false, Canceling: false,
	}
	onWorkspace := jobOnUnit(t, apply, workspace.InventoryTool)

	for _, tc := range []struct {
		name   string
		jobs   jobClaimReader
		denied bool
	}{
		{"no job store", nil, true},
		{"the unit of another tool", fakeJobReader{jobs: map[job.ID]job.Job{onWorkspace.ID: onWorkspace}}, true},
		{"a store fault", failingJobReader{err: errWritesStoreDown}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := jobStackWrites{claims: newJobClaimSubjects(tc.jobs, nil)}

			err := w.CheckStateWrite(t.Context(), "job-a", "same-1")
			if err == nil || errors.Is(err, identity.ErrDenied) != tc.denied {
				t.Fatalf("CheckStateWrite() = %v, want an error with denied = %v", err, tc.denied)
			}
		})
	}
}
