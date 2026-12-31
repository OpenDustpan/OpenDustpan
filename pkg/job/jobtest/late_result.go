//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package jobtest

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
)

// lateResult is a job that a person cancels, whose lease then ends, and whose executor
// sends its result after that.
type lateResult struct {
	name string
	// work writes the step records of the executor before the cancel.
	work func(t *testing.T, h Harness, a *job.Assignment)
	late job.Outcome
	want job.State
	// reason is a part of the reason of the ended job.
	reason string
}

func lateResults() []lateResult {
	killed := job.Outcome{
		LeaseLost:     false,
		Succeeded:     false,
		Message:       "step apply: the claim is lost",
		ResourcesLeft: nil,
	}
	began := func(step string) func(*testing.T, Harness, *job.Assignment) {
		return func(t *testing.T, h Harness, a *job.Assignment) {
			t.Helper()
			record(t, h, a, begun(a, step))
		}
	}

	return []lateResult{
		{noChangeBegan, began(stepPrepare), killed, job.StateCanceled, canceledBy},
		{changeBegan, began(stepApply), killed, job.StateFailed, "stopped during step"},
		// The server takes no result after the lease today. When it does, a success that the
		// step records prove can end this job another way, so this case then changes.
		{"a change ended", endSteps, succeeded(), job.StateFailed, "stopped after step"},
	}
}

// testLateResultOfCancel checks that a result after the end of the lease does not decide the
// end of a canceled job, before or after the next claimer ends its phase. The step records
// decide it: canceled when no change began, and failed when one began.
func testLateResultOfCancel(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	tests := lateResults()

	for i := range tests {
		tc := &tests[i]
		j := dispatched(t, h, f, plannedJob{unit: unitName(i), op: job.OperationRefresh, steps: changeSteps()})
		a := claim(t, h, runnerOne, longRenew, runnerKind(&j))
		tc.work(t, h, &a)

		// Renew refuses a claim with a requested cancel, so the lease gets short before
		// the cancel.
		shorten(t, h, &a)
		cancelWithReason(t, h, f, j.ID)
		expired(t, a.Claim)

		refuseLate(t, h, &a, tc, job.StateCanceling)
		noWork(t, h, runnerTwo, runnerKind(&j), "after the lease of a canceled job ended, "+tc.name)

		got := jobOf(t, h, j.ID)
		if got.State != tc.want || !strings.Contains(got.Reason, tc.reason) {
			t.Fatalf("job after the lease ended during a cancel, %s = %s, %q; want %s, %q", tc.name, got.State,
				got.Reason, tc.want, tc.reason)
		}

		refuseLate(t, h, &a, tc, tc.want)

		if op := opState(t, h, a.Claim); op.State != durable.StateCanceled {
			t.Fatalf("operation after a late result, %s = %s, want canceled", tc.name, op.State)
		}
	}
}

// refuseLate sends the late result of tc and fails t unless the server refuses it and the
// job stays as it is, in the state want.
func refuseLate(t *testing.T, h Harness, a *job.Assignment, tc *lateResult, want job.State) {
	t.Helper()

	before := jobOf(t, h, a.Claim.Job)

	if err := h.Claimer.Finish(t.Context(), a.Claim, tc.late); !errors.Is(err, job.ErrClaimLost) {
		t.Fatalf("late result of a job that is %s, %s = %v, want ErrClaimLost", want, tc.name, err)
	}

	got := jobOf(t, h, a.Claim.Job)
	if got.State != want || got.Version != before.Version || got.Reason != before.Reason {
		t.Fatalf("job after a late result, %s = %s, version %d, %q; want %s, version %d, %q", tc.name, got.State,
			got.Version, got.Reason, want, before.Version, before.Reason)
	}
}
