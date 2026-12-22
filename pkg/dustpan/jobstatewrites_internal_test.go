package dustpan

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/jobwritestest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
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

	type (
		oneJob   = jobwritestest.Job[workspace.ID]
		lockPort = jobwritestest.LockPort[workspace.ID]
	)

	adapterOf := func(t *testing.T, j oneJob) jobStateWrites {
		t.Helper()

		stored := jobOnUnit(t, j, workspace.InventoryTool)

		return jobStateWrites{claims: newJobClaimSubjects(
			fakeJobReader{jobs: map[job.ID]job.Job{stored.ID: stored}}, nil,
		)}
	}

	jobwritestest.RunSuite(t, func(t *testing.T, j oneJob) jobwritestest.Port[workspace.ID] {
		t.Helper()

		return adapterOf(t, j)
	})
	jobwritestest.RunLockSuite(t, func(t *testing.T, j oneJob) lockPort {
		t.Helper()

		return adapterOf(t, j)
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

			port := jobStateWrites{claims: newJobClaimSubjects(tc.jobs, nil)}

			for method, err := range map[string]error{
				"CheckStateWrite": port.CheckStateWrite(t.Context(), "job-a", "ws-1"),
				"CheckLock":       port.CheckLock(t.Context(), "job-a", "ws-1"),
			} {
				if err == nil || errors.Is(err, identity.ErrDenied) != tc.denied {
					t.Errorf("%s() = %v, want an error with denied = %v", method, err, tc.denied)
				}
			}
		})
	}
}
