package workspacetest

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// JobWrite is the job that a JobWrites adapter must know in one case of the
// suite.
type JobWrite struct {
	// ID is the ID of the job.
	ID string
	// Holds is the workspace that the job holds.
	Holds workspace.ID
	// PassedApply reports whether the current phase passed change.apply.
	PassedApply bool
	// Ended reports whether the job ended.
	Ended bool
	// Canceling reports whether a cancel of the job runs.
	Canceling bool
}

// AnyJob is a workspace.JobWrites that lets each job write. It is for a test
// of a rule that is not the job model.
type AnyJob struct{}

var _ workspace.JobWrites = AnyJob{}

// CheckStateWrite implements workspace.JobWrites.
func (AnyJob) CheckStateWrite(context.Context, string, workspace.ID) error { return nil }

// CheckLock implements workspace.JobWrites.
func (AnyJob) CheckLock(context.Context, string, workspace.ID) error { return nil }

// JobWrites is a workspace.JobWrites in memory. It knows the jobs that it
// holds.
type JobWrites []JobWrite

var _ workspace.JobWrites = JobWrites{}

// CheckStateWrite implements workspace.JobWrites.
func (w JobWrites) CheckStateWrite(_ context.Context, jobID string, id workspace.ID) error {
	for _, j := range w {
		if jobID != "" && id != "" && j.ID == jobID && j.Holds == id && j.PassedApply && !j.Ended {
			return nil
		}
	}

	return fmt.Errorf("%w: the job writes no state", identity.ErrDenied)
}

// CheckLock implements workspace.JobWrites.
func (w JobWrites) CheckLock(_ context.Context, jobID string, id workspace.ID) error {
	for _, j := range w {
		if jobID != "" && id != "" && j.ID == jobID && j.Holds == id && !j.Canceling && !j.Ended {
			return nil
		}
	}

	return fmt.Errorf("%w: the job takes no lock", identity.ErrDenied)
}

// RunJobWritesSuite checks the contract of workspace.JobWrites. newPort
// returns an adapter that knows only the job j.
func RunJobWritesSuite(t *testing.T, newPort func(t *testing.T, j JobWrite) workspace.JobWrites) {
	t.Helper()

	const held, other = workspace.ID("ws-held"), workspace.ID("ws-other")

	apply := JobWrite{ID: claimJobA, Holds: held, PassedApply: true, Ended: false, Canceling: false}
	plan, ended, canceling, noUnit := apply, apply, apply, apply
	plan.PassedApply = false
	ended.Ended = true
	canceling.Canceling = true
	noUnit.Holds = ""

	tests := []struct {
		name    string
		job     JobWrite
		ask     string
		id      workspace.ID
		allowed bool
		// locks reports whether the job may take the lock.
		locks bool
	}{
		{name: "an apply phase writes its workspace", job: apply, ask: claimJobA, id: held, allowed: true, locks: true},
		{
			name:    "a canceling apply phase writes its workspace",
			job:     canceling,
			ask:     claimJobA,
			id:      held,
			allowed: true,
			locks:   false,
		},
		{name: "a plan phase writes nothing", job: plan, ask: claimJobA, id: held, allowed: false, locks: true},
		{name: "a job writes no other workspace", job: apply, ask: claimJobA, id: other, allowed: false, locks: false},
		{name: "a job that ended writes nothing", job: ended, ask: claimJobA, id: held, allowed: false, locks: false},
		{name: "an unknown job writes nothing", job: apply, ask: "job-b", id: held, allowed: false, locks: false},
		{name: "an empty job ID writes nothing", job: apply, ask: "", id: held, allowed: false, locks: false},
		{name: "a blank job ID writes nothing", job: apply, ask: " \t", id: held, allowed: false, locks: false},
		{
			name:    "an empty workspace ID matches no unit",
			job:     noUnit,
			ask:     claimJobA,
			id:      "",
			allowed: false,
			locks:   false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			port := newPort(t, tc.job)
			checkJobAnswer(t, "CheckStateWrite", port.CheckStateWrite(t.Context(), tc.ask, tc.id), tc.allowed)
			checkJobAnswer(t, "CheckLock", port.CheckLock(t.Context(), tc.ask, tc.id), tc.locks)
		})
	}
}

// checkJobAnswer checks the error of one method of the port: nil when the job may
// do it, and a denial when it may not.
func checkJobAnswer(t *testing.T, method string, err error, allowed bool) {
	t.Helper()

	if allowed && err != nil {
		t.Errorf("%s() = %v, want nil", method, err)
	}

	if !allowed && !errors.Is(err, identity.ErrDenied) {
		t.Errorf("%s() = %v, want identity.ErrDenied", method, err)
	}
}
