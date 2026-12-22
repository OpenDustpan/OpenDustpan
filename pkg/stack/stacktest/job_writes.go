package stacktest

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
)

// suiteJob is the job of the suite.
const suiteJob = "job-a"

// JobWrite is the job that a JobWrites adapter must know in one case of the
// suite.
type JobWrite struct {
	// ID is the ID of the job.
	ID string
	// Holds is the stack that the job holds.
	Holds stack.ID
	// PassedApply reports whether the current phase passed change.apply.
	PassedApply bool
	// Ended reports whether the job ended.
	Ended bool
	// Canceling reports whether a cancel of the job runs.
	Canceling bool
}

// AnyJob is a stack.JobWrites that lets each job write. It is for a test
// of a rule that is not the job model.
type AnyJob struct{}

var _ stack.JobWrites = AnyJob{}

// CheckStateWrite implements stack.JobWrites.
func (AnyJob) CheckStateWrite(context.Context, string, stack.ID) error { return nil }

// JobWrites is a stack.JobWrites in memory. It knows the jobs that it
// holds.
type JobWrites []JobWrite

var _ stack.JobWrites = JobWrites{}

// CheckStateWrite implements stack.JobWrites.
func (w JobWrites) CheckStateWrite(_ context.Context, jobID string, id stack.ID) error {
	for _, j := range w {
		if jobID != "" && id != "" && j.ID == jobID && j.Holds == id && j.PassedApply && !j.Ended {
			return nil
		}
	}

	return fmt.Errorf("%w: the job writes no state", identity.ErrDenied)
}

// RunJobWritesSuite checks the contract of stack.JobWrites. newPort
// returns an adapter that knows only the job j.
func RunJobWritesSuite(t *testing.T, newPort func(t *testing.T, j JobWrite) stack.JobWrites) {
	t.Helper()

	const held, other = stack.ID("stk-held"), stack.ID("stk-other")

	apply := JobWrite{ID: suiteJob, Holds: held, PassedApply: true, Ended: false, Canceling: false}
	plan, ended, canceling, noUnit := apply, apply, apply, apply
	plan.PassedApply = false
	ended.Ended = true
	canceling.Canceling = true
	noUnit.Holds = ""

	tests := []struct {
		name    string
		job     JobWrite
		ask     string
		id      stack.ID
		allowed bool
	}{
		{name: "an apply phase writes its stack", job: apply, ask: suiteJob, id: held, allowed: true},
		{name: "a canceling apply phase writes its stack", job: canceling, ask: suiteJob, id: held, allowed: true},
		{name: "a plan phase writes nothing", job: plan, ask: suiteJob, id: held, allowed: false},
		{name: "a job writes no other stack", job: apply, ask: suiteJob, id: other, allowed: false},
		{name: "a job that ended writes nothing", job: ended, ask: suiteJob, id: held, allowed: false},
		{name: "an unknown job writes nothing", job: apply, ask: "job-b", id: held, allowed: false},
		{name: "an empty job ID writes nothing", job: apply, ask: "", id: held, allowed: false},
		{name: "a blank job ID writes nothing", job: apply, ask: " \t", id: held, allowed: false},
		{name: "an empty stack ID matches no unit", job: noUnit, ask: suiteJob, id: "", allowed: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := newPort(t, tc.job).CheckStateWrite(t.Context(), tc.ask, tc.id)

			if tc.allowed && err != nil {
				t.Fatalf("CheckStateWrite() = %v, want nil", err)
			}

			if !tc.allowed && !errors.Is(err, identity.ErrDenied) {
				t.Fatalf("CheckStateWrite() = %v, want identity.ErrDenied", err)
			}
		})
	}
}
