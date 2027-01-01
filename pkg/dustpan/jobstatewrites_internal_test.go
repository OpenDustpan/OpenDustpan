package dustpan

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/jobwritestest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// errWritesStoreDown is the error of a job store that does not answer.
var errWritesStoreDown = errors.New("job store down")

// jobWritesNow is the time of the server in the suites of the job port.
func jobWritesNow() time.Time { return time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC) }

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
		stored.StateChangedAt = jobWritesNow()
	}

	if j.StepRuns {
		var step job.StepRecord

		step.Name, step.Token, step.StartedAt = "apply", 1, jobWritesNow()
		stored.Phases[current].Steps = []job.StepRecord{step}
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
		).withClock(jobWritesNow)}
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
		ID: "job-a", Holds: "ws-1", PassedApply: true, Ended: false, Canceling: false, StepRuns: false,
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

// TestJobStackWritesConformance runs the suite of the port of the update
// service on the adapter that reads the job record.
func TestJobStackWritesConformance(t *testing.T) {
	t.Parallel()

	jobwritestest.RunSuite(t, func(t *testing.T, j jobwritestest.Job[stack.ID]) jobwritestest.Port[stack.ID] {
		t.Helper()

		return stackWritesOf(t, j)
	})
	jobwritestest.RunLeaseSuite(t, func(t *testing.T, j jobwritestest.Job[stack.ID]) jobwritestest.LeasePort[stack.ID] {
		t.Helper()

		return stackWritesOf(t, j)
	})
	jobwritestest.RunEncryptSuite(t,
		func(t *testing.T, j jobwritestest.Job[stack.ID]) jobwritestest.EncryptPort[stack.ID] {
			t.Helper()

			return stackWritesOf(t, j)
		})
}

// stackWritesOf returns the adapter over a job store that holds only the job j.
func stackWritesOf(t *testing.T, j jobwritestest.Job[stack.ID]) jobStackWrites {
	t.Helper()

	stored := jobOnUnit(t, jobwritestest.Job[workspace.ID]{
		ID: j.ID, Holds: workspace.ID(j.Holds), PassedApply: j.PassedApply, Ended: j.Ended, Canceling: j.Canceling,
		StepRuns: j.StepRuns,
	}, stack.InventoryTool)

	return jobStackWrites{claims: newJobClaimSubjects(
		fakeJobReader{jobs: map[job.ID]job.Job{stored.ID: stored}}, nil,
	).withClock(jobWritesNow)}
}

// TestJobStackWritesFailClosed proves that the adapter refuses with no job
// store and for a job on a workspace with the same stable ID, and that a store
// fault is an error that is not a denial.
func TestJobStackWritesFailClosed(t *testing.T) {
	t.Parallel()

	apply := jobwritestest.Job[workspace.ID]{
		ID: "job-a", Holds: "same-1", PassedApply: true, Ended: false, Canceling: false, StepRuns: false,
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

			err = w.CheckLease(t.Context(), "job-a", "same-1")
			if err == nil || errors.Is(err, identity.ErrDenied) != tc.denied {
				t.Fatalf("CheckLease() = %v, want an error with denied = %v", err, tc.denied)
			}
		})
	}
}

// TestACanceledJobWritesUntilTheEndOfTheGrace proves that the adapter reads the age of
// the cancel itself, with the clock of the server, and does not rely on the token.
func TestACanceledJobWritesUntilTheEndOfTheGrace(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name    string
		at      time.Time
		allowed bool
	}{
		{"a new cancel", now, true},
		{"the end of the grace", now.Add(-runner.SessionCancelBound), true},
		{"after the grace", now.Add(-runner.SessionCancelBound - time.Second), false},
		{"a cancel with no time", time.Time{}, false},
		{"a cancel in the future", now.Add(time.Hour), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			j := jobOnUnit(t, jobwritestest.Job[workspace.ID]{
				ID: "job-a", Holds: "ws-1", PassedApply: true, Ended: false, Canceling: true, StepRuns: false,
			}, workspace.InventoryTool)
			j.StateChangedAt = tc.at

			port := jobStateWrites{claims: newJobClaimSubjects(
				fakeJobReader{jobs: map[job.ID]job.Job{j.ID: j}}, nil,
			).withClock(func() time.Time { return now })}

			err := port.CheckStateWrite(t.Context(), "job-a", "ws-1")
			if tc.allowed && err != nil || !tc.allowed && !errors.Is(err, identity.ErrDenied) {
				t.Fatalf("CheckStateWrite() = %v, want allowed = %t", err, tc.allowed)
			}

			// The lease of a Pulumi update ends at the same time.
			j = jobOnUnit(t, jobwritestest.Job[workspace.ID]{
				ID: "job-a", Holds: "stack-1", PassedApply: false, Ended: false, Canceling: true, StepRuns: false,
			}, stack.InventoryTool)
			j.StateChangedAt = tc.at

			leases := jobStackWrites{claims: newJobClaimSubjects(
				fakeJobReader{jobs: map[job.ID]job.Job{j.ID: j}}, nil,
			).withClock(func() time.Time { return now })}

			err = leases.CheckLease(t.Context(), "job-a", "stack-1")
			if tc.allowed && err != nil || !tc.allowed && !errors.Is(err, identity.ErrDenied) {
				t.Fatalf("CheckLease() = %v, want allowed = %t", err, tc.allowed)
			}
		})
	}
}
