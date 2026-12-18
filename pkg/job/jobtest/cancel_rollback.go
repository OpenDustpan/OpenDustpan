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

// RunCancelRollback checks a cancel request and the release by the executor.
// Each case retries the same write after the database accepts updates again.
func RunCancelRollback(t *testing.T, setup func(*testing.T) CancelFault) {
	t.Helper()

	for _, state := range []job.State{job.StateDispatched, job.StateRunning, job.StateCanceling} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			fault := setup(t)
			h := fault.Harness
			f := setUp(t, h)
			j := runApplyPhase(t, h, f)
			var a job.Assignment
			if state != job.StateDispatched {
				a = claim(t, h, runnerOne, longRenew, runnerKind(&j))
			}
			if state == job.StateCanceling {
				cancelJob(t, h, f, j.ID)
			}

			before := jobOf(t, h, j.ID)
			if before.State != state {
				t.Fatalf("job before the fault = %s, want %s", before.State, state)
			}
			attempt := func() error {
				if state == job.StateCanceling {
					return h.Claimer.Release(t.Context(), a.Claim, job.ReleaseGiveBack)
				}
				_, err := h.Jobs.Apply(t.Context(), change(&before, job.EventCancel), f.fence,
					[]audit.Entry{entry(f.unit, job.ActionJobCancel)})
				return err
			}
			checkCancelRollback(t, fault, f, &before, attempt)
		})
	}
}

func checkCancelRollback(t *testing.T, fault CancelFault, f fixture, before *job.Job, attempt func() error) {
	t.Helper()
	h := fault.Harness
	read := func() durable.Operation {
		t.Helper()
		op, err := h.Durable.Get(t.Context(), durable.ID(before.Phases[0].Operation))
		if err != nil {
			t.Fatalf("read the operation: %v", err)
		}
		return op
	}
	op := read()
	entries := len(allEntries(t, h, f))
	fault.Fail()
	if err := attempt(); err == nil {
		t.Fatal("cancel succeeded with a failed job update")
	}
	if got := jobOf(t, h, before.ID); !reflect.DeepEqual(*before, got) {
		t.Fatalf("failed cancel changed the job from %s version %d to %s version %d", before.State, before.Version,
			got.State, got.Version)
	}
	if got := read(); !reflect.DeepEqual(op, got) {
		t.Fatalf("failed cancel changed operation %s", op.ID)
	}
	if got := len(allEntries(t, h, f)); got != entries {
		t.Fatalf("audit entries after failed cancel = %d, want %d", got, entries)
	}

	fault.Restore()
	if err := attempt(); err != nil {
		t.Fatalf("retry cancel: %v", err)
	}
	got := read()
	if before.State == job.StateRunning {
		assertState(t, h, before.ID, job.StateCanceling)
		if got.State != durable.StateRunning || !got.CancelRequested {
			t.Fatal("retry did not request cancel of the running operation")
		}
		return
	}
	assertState(t, h, before.ID, job.StateCanceled)
	if got.State != durable.StateCanceled {
		t.Fatalf("operation after retry = %s, want canceled", got.State)
	}
}
