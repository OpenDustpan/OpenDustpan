// Package jobwritestest holds the conformance suite of the port that answers
// whether a job may write the state of a unit or take its lock, and adapters of the port for
// tests. The state service of each tool has such a port with its own ID type.
package jobwritestest

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

// suiteJob is the job of the suite, and otherJob is a job that the adapter does not know.
const (
	suiteJob = "job-a"
	otherJob = "job-b"
)

// noUnitCase is the name of the case of a job with no unit.
const noUnitCase = "an empty unit ID matches no unit"

// Port answers whether the job jobID may write the state of the unit id.
type Port[ID ~string] interface {
	CheckStateWrite(ctx context.Context, jobID string, id ID) error
}

// LockPort answers whether the job jobID may take the lock of the unit id.
type LockPort[ID ~string] interface {
	CheckLock(ctx context.Context, jobID string, id ID) error
}

// EncryptPort answers whether the job jobID may encrypt a value for the unit id.
type EncryptPort[ID ~string] interface {
	CheckEncrypt(ctx context.Context, jobID string, id ID) error
}

// LeasePort answers whether the job jobID may use the lease of an update of the unit id.
type LeasePort[ID ~string] interface {
	CheckLease(ctx context.Context, jobID string, id ID) error
}

// Job is the job that an adapter must know in one case of the suite.
type Job[ID ~string] struct {
	// ID is the ID of the job.
	ID string
	// Holds is the unit that the job holds.
	Holds ID
	// PassedApply reports whether the current phase passed change.apply.
	PassedApply bool
	// Ended reports whether the job ended.
	Ended bool
	// Canceling reports whether a cancel of the job runs.
	Canceling bool
	// StepRuns reports whether a step of the current phase runs.
	StepRuns bool
}

// AnyJob is a Port that lets each job write. It is for a test
// of a rule that is not the job model.
type AnyJob[ID ~string] struct{}

// CheckStateWrite implements Port.
func (AnyJob[ID]) CheckStateWrite(context.Context, string, ID) error { return nil }

// CheckLock implements LockPort.
func (AnyJob[ID]) CheckLock(context.Context, string, ID) error { return nil }

// CheckEncrypt implements EncryptPort.
func (AnyJob[ID]) CheckEncrypt(context.Context, string, ID) error { return nil }

// CheckLease implements LeasePort.
func (AnyJob[ID]) CheckLease(context.Context, string, ID) error { return nil }

// Jobs is a Port in memory. It knows the jobs that it holds.
type Jobs[ID ~string] []Job[ID]

// CheckStateWrite implements Port.
func (w Jobs[ID]) CheckStateWrite(_ context.Context, jobID string, id ID) error {
	for _, j := range w {
		if jobID != "" && id != "" && j.ID == jobID && j.Holds == id && j.PassedApply && !j.Ended {
			return nil
		}
	}

	return fmt.Errorf("%w: the job writes no state", identity.ErrDenied)
}

// CheckLock implements LockPort.
func (w Jobs[ID]) CheckLock(_ context.Context, jobID string, id ID) error {
	for _, j := range w {
		if jobID != "" && id != "" && j.ID == jobID && j.Holds == id && !j.Canceling && !j.Ended {
			return nil
		}
	}

	return fmt.Errorf("%w: the job takes no lock", identity.ErrDenied)
}

// CheckLease implements LeasePort.
func (w Jobs[ID]) CheckLease(_ context.Context, jobID string, id ID) error {
	for _, j := range w {
		if jobID != "" && id != "" && j.ID == jobID && j.Holds == id && !j.Ended {
			return nil
		}
	}

	return fmt.Errorf("%w: the job uses no lease", identity.ErrDenied)
}

// CheckEncrypt implements EncryptPort.
func (w Jobs[ID]) CheckEncrypt(ctx context.Context, jobID string, id ID) error {
	if err := w.CheckStateWrite(ctx, jobID, id); err != nil {
		return err
	}

	for _, j := range w {
		if j.ID == jobID && j.Canceling && !j.StepRuns {
			return fmt.Errorf("%w: the canceled job encrypts nothing", identity.ErrDenied)
		}
	}

	return nil
}

// RunSuite checks the contract of the port. newPort returns an adapter that
// knows only the job j.
func RunSuite[ID ~string](t *testing.T, newPort func(t *testing.T, j Job[ID]) Port[ID]) {
	t.Helper()

	held, other := ID("unit-held"), ID("unit-other")

	apply := Job[ID]{ID: suiteJob, Holds: held, PassedApply: true, Ended: false, Canceling: false, StepRuns: false}
	plan, ended, canceling, noUnit := apply, apply, apply, apply
	plan.PassedApply = false
	ended.Ended = true
	canceling.Canceling = true
	noUnit.Holds = ""

	tests := []struct {
		name    string
		job     Job[ID]
		ask     string
		id      ID
		allowed bool
	}{
		{name: "an apply phase writes its unit", job: apply, ask: suiteJob, id: held, allowed: true},
		{name: "a canceling apply phase writes its unit", job: canceling, ask: suiteJob, id: held, allowed: true},
		{name: "a plan phase writes nothing", job: plan, ask: suiteJob, id: held, allowed: false},
		{name: "a job writes no other unit", job: apply, ask: suiteJob, id: other, allowed: false},
		{name: "a job that ended writes nothing", job: ended, ask: suiteJob, id: held, allowed: false},
		{name: "an unknown job writes nothing", job: apply, ask: otherJob, id: held, allowed: false},
		{name: "an empty job ID writes nothing", job: apply, ask: "", id: held, allowed: false},
		{name: "a blank job ID writes nothing", job: apply, ask: " \t", id: held, allowed: false},
		{name: noUnitCase, job: noUnit, ask: suiteJob, id: "", allowed: false},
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

// RunLockSuite checks the contract of LockPort. newPort returns an adapter that
// knows only the job j.
func RunLockSuite[ID ~string](t *testing.T, newPort func(t *testing.T, j Job[ID]) LockPort[ID]) {
	t.Helper()

	held, other := ID("unit-held"), ID("unit-other")

	apply := Job[ID]{ID: suiteJob, Holds: held, PassedApply: true, Ended: false, Canceling: false, StepRuns: false}
	plan, ended, canceling, noUnit := apply, apply, apply, apply
	plan.PassedApply = false
	ended.Ended = true
	canceling.Canceling = true
	noUnit.Holds = ""

	tests := []struct {
		name string
		job  Job[ID]
		ask  string
		id   ID
		want error
	}{
		{name: "an apply phase locks its unit", job: apply, ask: suiteJob, id: held, want: nil},
		{name: "a plan phase locks its unit", job: plan, ask: suiteJob, id: held, want: nil},
		{name: "a canceling job takes no lock", job: canceling, ask: suiteJob, id: held, want: identity.ErrDenied},
		{name: "a job locks no other unit", job: apply, ask: suiteJob, id: other, want: identity.ErrDenied},
		{name: "a job that ended takes no lock", job: ended, ask: suiteJob, id: held, want: identity.ErrDenied},
		{name: "an unknown job takes no lock", job: apply, ask: otherJob, id: held, want: identity.ErrDenied},
		{name: "an empty job ID takes no lock", job: apply, ask: "", id: held, want: identity.ErrDenied},
		{name: "a blank job ID takes no lock", job: apply, ask: " \t", id: held, want: identity.ErrDenied},
		{name: noUnitCase, job: noUnit, ask: suiteJob, id: "", want: identity.ErrDenied},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if err := newPort(t, tc.job).CheckLock(t.Context(), tc.ask, tc.id); !errors.Is(err, tc.want) {
				t.Fatalf("CheckLock() = %v, want %v", err, tc.want)
			}
		})
	}
}

// RunEncryptSuite checks the contract of EncryptPort. newPort returns an adapter that
// knows only the job j.
func RunEncryptSuite[ID ~string](t *testing.T, newPort func(t *testing.T, j Job[ID]) EncryptPort[ID]) {
	t.Helper()

	held, other := ID("unit-held"), ID("unit-other")

	apply := Job[ID]{ID: suiteJob, Holds: held, PassedApply: true, Ended: false, Canceling: false, StepRuns: false}
	canceling := apply
	canceling.Canceling, canceling.StepRuns = true, true
	plan, idle, ended, noUnit := canceling, canceling, canceling, canceling
	plan.PassedApply = false
	idle.StepRuns = false
	ended.Ended = true
	noUnit.Holds = ""

	tests := []struct {
		name string
		job  Job[ID]
		ask  string
		id   ID
		want error
	}{
		{name: "an apply phase encrypts between its steps", job: apply, ask: suiteJob, id: held, want: nil},
		{name: "a canceled apply step encrypts", job: canceling, ask: suiteJob, id: held, want: nil},
		{name: "a canceled job with no step", job: idle, ask: suiteJob, id: held, want: identity.ErrDenied},
		{name: "a canceled plan step", job: plan, ask: suiteJob, id: held, want: identity.ErrDenied},
		{name: "another unit", job: canceling, ask: suiteJob, id: other, want: identity.ErrDenied},
		{name: "a job that ended", job: ended, ask: suiteJob, id: held, want: identity.ErrDenied},
		{name: "an unknown job", job: canceling, ask: otherJob, id: held, want: identity.ErrDenied},
		{name: "an empty job ID", job: canceling, ask: "", id: held, want: identity.ErrDenied},
		{name: "a blank job ID", job: canceling, ask: " \t", id: held, want: identity.ErrDenied},
		{name: noUnitCase, job: noUnit, ask: suiteJob, id: "", want: identity.ErrDenied},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if err := newPort(t, tc.job).CheckEncrypt(t.Context(), tc.ask, tc.id); !errors.Is(err, tc.want) {
				t.Fatalf("CheckEncrypt() = %v, want %v", err, tc.want)
			}
		})
	}
}

// RunLeaseSuite checks the contract of LeasePort. newPort returns an adapter that
// knows only the job j.
func RunLeaseSuite[ID ~string](t *testing.T, newPort func(t *testing.T, j Job[ID]) LeasePort[ID]) {
	t.Helper()

	held, other := ID("unit-held"), ID("unit-other")

	apply := Job[ID]{ID: suiteJob, Holds: held, PassedApply: true, Ended: false, Canceling: false, StepRuns: false}
	plan, ended, canceling, noUnit := apply, apply, apply, apply
	plan.PassedApply = false
	ended.Ended = true
	canceling.Canceling = true
	noUnit.Holds = ""

	tests := []struct {
		name string
		job  Job[ID]
		ask  string
		id   ID
		want error
	}{
		{name: "an apply phase uses its lease", job: apply, ask: suiteJob, id: held, want: nil},
		{name: "a plan phase uses its lease", job: plan, ask: suiteJob, id: held, want: nil},
		{name: "a canceling job uses its lease", job: canceling, ask: suiteJob, id: held, want: nil},
		{name: "a job uses no lease of another unit", job: apply, ask: suiteJob, id: other, want: identity.ErrDenied},
		{name: "a job that ended uses no lease", job: ended, ask: suiteJob, id: held, want: identity.ErrDenied},
		{name: "an unknown job uses no lease", job: apply, ask: otherJob, id: held, want: identity.ErrDenied},
		{name: "an empty job ID uses no lease", job: apply, ask: "", id: held, want: identity.ErrDenied},
		{name: "a blank job ID uses no lease", job: apply, ask: " \t", id: held, want: identity.ErrDenied},
		{name: noUnitCase, job: noUnit, ask: suiteJob, id: "", want: identity.ErrDenied},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if err := newPort(t, tc.job).CheckLease(t.Context(), tc.ask, tc.id); !errors.Is(err, tc.want) {
				t.Fatalf("CheckLease() = %v, want %v", err, tc.want)
			}
		})
	}
}
