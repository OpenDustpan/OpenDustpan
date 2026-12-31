package jobtest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// errCountStore is the error of a store that does not answer the count.
var errCountStore = errors.New("the state store does not answer")

// leftResources is the count of a unit that a destroy did not empty.
const leftResources = 3

// destroyResultCases returns the cases of the resources that a destroy left.
func destroyResultCases() []suiteCase {
	return []suiteCase{
		{"destroy result: the resources in the state decide the end of a destroy", testDestroyResult},
		{"destroy result: a count that fails ends nothing, and the next try can end the phase", testDestroyResultFault},
		{"destroy result: another operation needs no count", testDestroyResultOtherOperation},
	}
}

// fixedCount answers each count with n and err, and keeps the units that it met.
type fixedCount struct {
	n     int64
	err   error
	asked []identity.Object
}

// Remaining returns the fixed answer.
func (f *fixedCount) Remaining(_ context.Context, unit identity.Object) (int64, error) {
	f.asked = append(f.asked, unit)

	return f.n, f.err
}

// countingClaimer returns a claimer over the stores of h that counts with count. A nil
// count leaves the claimer without one.
func countingClaimer(t *testing.T, h Harness, count *fixedCount) *job.DurableClaimer {
	t.Helper()

	c := allowApplyClaimer(t, job.ApplyClaimerConfig{
		Jobs: h.Jobs, Operations: h.Durable, Namespaces: h.Namespaces, Gates: NoGates{}, Gate: nil, Denials: nil,
	})

	if count == nil {
		return c
	}

	if err := c.UseRemainingResources(count); err != nil {
		t.Fatalf("UseRemainingResources = %v", err)
	}

	return c
}

// applyAtEnd returns the claim of the apply phase of a job of op on the unit with the
// name unit, whose steps all ended with the exit code 0. A plan phase before it stored
// its plan.
func applyAtEnd(t *testing.T, h Harness, f fixture, unit string, op job.Operation) job.Assignment {
	t.Helper()

	obj, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", unit)
	if err != nil {
		t.Fatalf("CreateUnit(%s) = %v", unit, err)
	}

	f.unit = obj

	j := newJob(obj, op, "")
	if op != job.OperationRefresh {
		j = plannedAt(obj, op, "", time.Now())
	}

	j.Spec.Steps = changeSteps()
	stored := create(t, h, f, j, nil)
	apply(t, h, f, dispatch(&stored))

	a := claim(t, h, runnerOne, longRenew, runnerKind(&stored))
	endSteps(t, h, &a)

	return a
}

// currentState is the name of the current state of the unit in the tests of the count of
// the runner.
const currentState = "the current state"

// encrypted returns the count of a state that the client encrypted.
func encrypted() *fixedCount {
	return &fixedCount{n: 0, err: &job.EncryptedStateError{State: currentState}, asked: nil}
}

// succeeded returns the outcome of a phase that succeeded, with no message and no count.
func succeeded() job.Outcome {
	return job.Outcome{LeaseLost: false, Succeeded: true, Message: "", ResourcesLeft: nil, UnstoredState: nil}
}

// counted returns the count n of a runner in the current state.
func counted(n int64) *job.ResourceCount {
	return &job.ResourceCount{Resources: n, State: currentState}
}

// destroyEnd is an end of a destroy: the count of the server, the count left of the
// runner, and what the job then shows.
type destroyEnd struct {
	name   string
	count  *fixedCount
	left   *job.ResourceCount
	state  job.State
	reason string
}

// destroyEnds returns the ends where the server counts.
func destroyEnds() []destroyEnd {
	return []destroyEnd{
		{"nothing is left", &fixedCount{n: 0, err: nil, asked: nil}, nil, job.StateSucceeded, ""},
		{
			"one resource is left", &fixedCount{n: 1, err: nil, asked: nil}, nil, job.StateFailed,
			"the destroy left 1 resource in the state",
		},
		{
			"three resources are left", &fixedCount{n: leftResources, err: nil, asked: nil}, nil, job.StateFailed,
			"the destroy left 3 resources in the state",
		},
		{
			"nobody can count", &fixedCount{n: 0, err: job.ErrStateNotCountable, asked: nil}, nil, job.StateFailed,
			job.ReasonDestroyNotConfirmed,
		},
		{
			"a create did not finish",
			&fixedCount{n: 0, err: job.ErrCreateNotFinished, asked: nil},
			nil,
			job.StateFailed,
			job.ReasonCreateNotFinished,
		},
		{
			"a count below 0", &fixedCount{n: -1, err: nil, asked: nil}, nil, job.StateFailed,
			job.ReasonDestroyNotConfirmed,
		},
		{
			"the server counts and the runner differs", &fixedCount{n: 1, err: nil, asked: nil}, counted(0),
			job.StateFailed, "the destroy left 1 resource in the state",
		},
		{
			"the runner counts in a damaged state", &fixedCount{n: 0, err: job.ErrStateNotCountable, asked: nil},
			counted(0), job.StateFailed, job.ReasonDestroyNotConfirmed,
		},
		{"a claimer with no count", nil, counted(0), job.StateFailed, job.ReasonDestroyNotConfirmed},
	}
}

// encryptedDestroyEnds returns the ends where the client encrypted the state.
func encryptedDestroyEnds() []destroyEnd {
	return []destroyEnd{
		{
			"the runner counts nothing in an encrypted state", encrypted(), counted(0), job.StateSucceeded,
			job.ReasonRunnerCountedNone,
		},
		{
			"the runner counts resources in an encrypted state", encrypted(), counted(leftResources), job.StateFailed,
			"the destroy left 3 resources in the state. The runner counted",
		},
		{
			"the runner counts nothing in another state", encrypted(),
			&job.ResourceCount{Resources: 0, State: "another state"}, job.StateFailed, job.ReasonRunnerCountedOther,
		},
		{
			"the runner names no state", encrypted(), &job.ResourceCount{Resources: 0, State: ""}, job.StateFailed,
			job.ReasonRunnerCountedOther,
		},
		{
			"an encrypted state with no name",
			&fixedCount{n: 0, err: &job.EncryptedStateError{State: ""}, asked: nil},
			&job.ResourceCount{Resources: 0, State: ""}, job.StateFailed, job.ReasonDestroyNotConfirmed,
		},
		{"no count of an encrypted state", encrypted(), nil, job.StateFailed, job.ReasonDestroyNotConfirmed},
		{
			"a count below 0 of an encrypted state", encrypted(), counted(-1), job.StateFailed,
			job.ReasonDestroyNotConfirmed,
		},
	}
}

func testDestroyResult(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	tests := append(destroyEnds(), encryptedDestroyEnds()...)
	for i, tc := range tests {
		a := applyAtEnd(t, h, f, unitName(i), job.OperationDestroy)
		c := countingClaimer(t, h, tc.count)

		o := job.Outcome{
			LeaseLost:     false,
			Succeeded:     true,
			Message:       "the words of the runner",
			ResourcesLeft: tc.left,
			UnstoredState: nil,
		}
		if err := c.Finish(t.Context(), a.Claim, o); err != nil {
			t.Fatalf("Finish, %s = %v", tc.name, err)
		}

		got := jobOf(t, h, a.Claim.Job)
		if got.State != tc.state || !strings.Contains(got.Reason, tc.reason) ||
			!strings.HasSuffix(got.Reason, missingStateReason) ||
			(tc.reason == "" && got.Reason != missingStateReason) {
			t.Fatalf("job, %s = %s, %q; want %s, %q", tc.name, got.State, got.Reason, tc.state, tc.reason)
		}

		if tc.count != nil && (len(tc.count.asked) != 1 || tc.count.asked[0].UnitID() != got.Spec.Unit.UnitID()) {
			t.Fatalf("the count met %v, %s; want the unit %s one time", tc.count.asked, tc.name, got.Spec.Unit)
		}
	}
}

func testDestroyResultFault(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	a := applyAtEnd(t, h, f, unitName(0), job.OperationDestroy)
	count := &fixedCount{n: 0, err: errCountStore, asked: nil}
	c := countingClaimer(t, h, count)
	success := succeeded()

	if err := c.Finish(t.Context(), a.Claim, success); !errors.Is(err, errCountStore) {
		t.Fatalf("Finish with a count that fails = %v; want %v", err, errCountStore)
	}

	assertState(t, h, a.Claim.Job, job.StateRunning)

	if op := opState(t, h, a.Claim); op.State != durable.StateRunning {
		t.Fatalf("operation after a count that fails = %s; want %s", op.State, durable.StateRunning)
	}

	count.err = nil

	if err := c.Finish(t.Context(), a.Claim, success); err != nil {
		t.Fatalf("the second Finish = %v", err)
	}

	assertState(t, h, a.Claim.Job, job.StateSucceeded)
}

func testDestroyResultOtherOperation(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for i, op := range []job.Operation{job.OperationApply, job.OperationRefresh} {
		a := applyAtEnd(t, h, f, unitName(i), op)
		count := &fixedCount{n: leftResources, err: nil, asked: nil}

		err := countingClaimer(
			t,
			h,
			count,
		).Finish(t.Context(), a.Claim, succeeded())
		if err != nil {
			t.Fatalf("Finish of %s = %v", op, err)
		}

		assertState(t, h, a.Claim.Job, job.StateSucceeded)

		if len(count.asked) != 0 {
			t.Fatalf("the end of %s asked for a count", op)
		}
	}

	// A destroy that failed keeps its own reason and needs no count.
	a := applyAtEnd(t, h, f, "unit-failed", job.OperationDestroy)
	count := &fixedCount{n: leftResources, err: nil, asked: nil}

	err := countingClaimer(
		t,
		h,
		count,
	).Finish(t.Context(), a.Claim, job.Outcome{LeaseLost: false, Succeeded: false, Message: "the program stopped", ResourcesLeft: nil, UnstoredState: nil})
	if err != nil {
		t.Fatalf("Finish of a failed destroy = %v", err)
	}

	got := jobOf(t, h, a.Claim.Job)
	if got.State != job.StateFailed || !strings.Contains(got.Reason, "the program stopped") || len(count.asked) != 0 {
		t.Fatalf("failed destroy = %s, %q, %d counts; want failed, the program stopped, 0", got.State, got.Reason,
			len(count.asked))
	}
}
