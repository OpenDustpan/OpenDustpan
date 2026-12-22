package jobtest

import (
	"reflect"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
)

// CancelFault can fail the update of the job row inside its transaction. The
// store writes the job row after the operation, so a failed cancel leaves the
// operation unchanged only when the store rolls back the whole transaction.
type CancelFault struct {
	Harness

	Fail    func()
	Restore func()
}

// rollbackCase is a job in one state before the fault. The case checks
// operation, the durable operation that the job has. abandons says that the
// cancel also starts the operation that abandons the delivery.
type rollbackCase struct {
	before    job.Job
	operation durable.ID
	attempt   func() error
	after     job.State
	opAfter   durable.State
	requested bool
	abandons  bool
}

// RunCancelRollback checks a cancel request in each state that a cancel can
// change, and the release by the executor. Each case retries the same write
// after the database accepts updates again.
func RunCancelRollback(t *testing.T, setup func(*testing.T) CancelFault) {
	t.Helper()

	for _, state := range []job.State{
		job.StateQueued, job.StateAwaitingApproval, job.StateDispatched, job.StateRunning, job.StateCanceling,
		job.StateAwaitingState,
	} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()

			fault := setup(t)
			f := setUp(t, fault.Harness)
			c := newRollbackCase(t, fault.Harness, f, state)

			if c.before.State != state {
				t.Fatalf("job before the fault = %s, want %s", c.before.State, state)
			}

			checkCancelRollback(t, fault, f, &c)
		})
	}
}

// rollbackJob stores a job for the case of state. The case of canceling
// starts from a running job.
func rollbackJob(t *testing.T, h Harness, f fixture, state job.State) job.Job {
	t.Helper()

	if state == job.StateAwaitingState {
		// The helper leaves the claim of the deliver phase open, and the
		// cancel does not change it.
		return deliver(t, h, f, f.unit, job.DeliveryReviewRequest)
	}

	if state == job.StateDispatched || state == job.StateRunning || state == job.StateCanceling {
		return runApplyPhase(t, h, f)
	}

	j := queuedAfterPlan(t, h, f)
	if state == job.StateAwaitingApproval {
		return apply(t, h, f, change(&j, job.EventNeedApproval))
	}

	return j
}

// newRollbackCase stores a job in state, and returns the write that the case
// makes and what the job and its operation are after it.
func newRollbackCase(t *testing.T, h Harness, f fixture, state job.State) rollbackCase {
	t.Helper()

	var (
		c rollbackCase
		a job.Assignment
	)

	c.before = rollbackJob(t, h, f, state)
	c.after, c.opAfter = job.StateCanceled, durable.StateCanceled

	if state == job.StateQueued || state == job.StateAwaitingApproval {
		c.opAfter = durable.StateSucceeded
	}

	if state == job.StateAwaitingState {
		c.opAfter, c.abandons = durable.StateRunning, true
	}

	if state == job.StateRunning || state == job.StateCanceling {
		a = claim(t, h, runnerOne, longRenew, runnerKind(&c.before))
		c.before = jobOf(t, h, c.before.ID)
	}

	c.attempt = func() error {
		_, err := h.Jobs.Apply(t.Context(), change(&c.before, job.EventCancel), f.fence,
			[]audit.Entry{entry(f.unit, job.ActionJobCancel)})

		return err
	}

	if state == job.StateRunning {
		c.after, c.opAfter, c.requested = job.StateCanceling, durable.StateRunning, true
	}

	if state == job.StateCanceling {
		c.before, c.requested = cancelJob(t, h, f, c.before.ID), true
		c.attempt = func() error { return h.Claimer.Release(t.Context(), a.Claim, job.ReleaseGiveBack) }
	}

	c.before = jobOf(t, h, c.before.ID)
	c.operation = durable.ID(c.before.Phases[0].Operation)

	return c
}

// abandonCount returns how many operations that abandon a delivery exist.
func abandonCount(t *testing.T, h Harness) int {
	t.Helper()

	ops, err := h.Durable.List(t.Context(), durable.Filter{Kind: job.KindAbandon, States: nil, Limit: operationPage})
	if err != nil {
		t.Fatalf("list the %s operations: %v", job.KindAbandon, err)
	}

	return len(ops)
}

func checkCancelRollback(t *testing.T, fault CancelFault, f fixture, c *rollbackCase) {
	t.Helper()

	h := fault.Harness
	read := func() durable.Operation {
		t.Helper()

		op, err := h.Durable.Get(t.Context(), c.operation)
		if err != nil {
			t.Fatalf("read the operation: %v", err)
		}

		return op
	}
	op := read()
	entries := len(allEntries(t, h, f))

	fault.Fail()

	if err := c.attempt(); err == nil {
		t.Fatal("cancel succeeded with a failed job update")
	}

	if got := jobOf(t, h, c.before.ID); !reflect.DeepEqual(c.before, got) {
		t.Fatalf("failed cancel changed the job from %s version %d to %s version %d", c.before.State,
			c.before.Version, got.State, got.Version)
	}

	if got := read(); !reflect.DeepEqual(op, got) {
		t.Fatalf("failed cancel changed operation %s", op.ID)
	}

	if n := abandonCount(t, h); n != 0 {
		t.Fatalf("%s operations after a failed cancel = %d, want 0", job.KindAbandon, n)
	}

	if got := len(allEntries(t, h, f)); got != entries {
		t.Fatalf("audit entries after failed cancel = %d, want %d", got, entries)
	}

	fault.Restore()

	if err := c.attempt(); err != nil {
		t.Fatalf("retry cancel: %v", err)
	}

	assertState(t, h, c.before.ID, c.after)

	if got := read(); got.State != c.opAfter || got.CancelRequested != c.requested {
		t.Fatalf("operation after retry = %s, cancel %v; want %s, cancel %v", got.State, got.CancelRequested,
			c.opAfter, c.requested)
	}

	if n := abandonCount(t, h); (n == 1) != c.abandons {
		t.Fatalf("%s operations after retry = %d, want one: %v", job.KindAbandon, n, c.abandons)
	}
}
