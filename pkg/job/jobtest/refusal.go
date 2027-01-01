package jobtest

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
)

// testReleaseRefusalCancel proves that a refusal at the bound during a cancel
// ends the job canceled: the refusal does not hide the cancel with a failed
// phase.
//
// Removal test: let the bound fail the phase of a canceling job, and the job
// ends failed with the reason of the bound.
func testReleaseRefusalCancel(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := dispatched(t, h, f, plannedJob{unit: "", op: job.OperationPlan, steps: nil})

	refuseBelowBound(t, h, &j, job.ReleaseStepUserRefused)

	a := claim(t, h, runnerOne, time.Minute, runnerKind(&j))
	cancelJob(t, h, f, j.ID)

	if err := h.Claimer.Release(t.Context(), a.Claim, job.ReleaseStepUserRefused); err != nil {
		t.Fatalf("Release %d during a cancel = %v", job.MaxRefusals, err)
	}

	if got := jobOf(t, h, j.ID); got.State != job.StateCanceled || strings.HasPrefix(got.Reason, job.ReasonRefused) {
		t.Fatalf("job after a refusal at the bound during a cancel = %s, %q; want canceled", got.State, got.Reason)
	}

	if op := opState(t, h, a.Claim); op.State != durable.StateCanceled {
		t.Fatalf("operation after a refusal at the bound during a cancel = %s, want canceled", op.State)
	}
}

// testReleaseRefusalAfterChange proves that the third refusal of a phase whose
// changing step began fails the phase with the reason that tells a person to read
// the state. The reason of the bound does not hide it.
//
// Removal test: let the bound replace the reason of a phase that already failed.
func testReleaseRefusalAfterChange(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := dispatched(t, h, f, plannedJob{unit: "", op: job.OperationRefresh, steps: changeSteps()})

	refuseBelowBound(t, h, &j, job.ReleaseSandboxStartFailed)

	a := claim(t, h, runnerOne, time.Minute, runnerKind(&j))
	record(t, h, &a, beginApply(&a))

	if err := h.Claimer.Release(t.Context(), a.Claim, job.ReleaseSandboxStartFailed); err != nil {
		t.Fatalf("Release %d after a change = %v", job.MaxRefusals, err)
	}

	got := jobOf(t, h, j.ID)
	if got.State != job.StateFailed || !strings.Contains(got.Reason, "read the state") {
		t.Fatalf("job after a refusal at the bound after a change = %s, %q; want failed with the warning", got.State,
			got.Reason)
	}
}

// testRefusalOnOtherEvent sends a change that counts a refusal on the end of a
// finished phase directly to the store. The store refuses it with ErrInvalid
// and changes nothing: only a release or a failed phase counts a refusal.
//
// Removal test: remove the check of the event in the store, and the phase ends
// with a refusal count.
func testRefusalOnOtherEvent(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := dispatched(t, h, f, plannedJob{unit: "", op: job.OperationPlan, steps: nil})
	a := claim(t, h, runnerOne, time.Minute, runnerKind(&j))
	before := jobOf(t, h, j.ID)

	c := change(&before, job.EventLastPhaseDone)
	c.End = &job.OperationEnd{
		Claim:         a.Claim.Claim,
		Kind:          job.EndComplete,
		Reported:      false,
		LeaseLost:     false,
		Refusal:       job.ReleaseLauncherExit,
		Delay:         0,
		Avoid:         nil,
		Failure:       durable.Failure{Message: "", Final: false, RetryAfter: 0},
		UnstoredState: nil,
		NoPush:        "",
	}

	if _, err := h.Jobs.Apply(t.Context(), c, f.fence, nil); !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("EventLastPhaseDone with a refusal = %v, want ErrInvalid", err)
	}

	got := jobOf(t, h, j.ID)
	if got.Version != before.Version || got.State != before.State || len(got.Phases[0].Refusals) != 0 {
		t.Fatalf("job after the refused change = version %d, %s, %d refusals; want version %d, %s, 0",
			got.Version, got.State, len(got.Phases[0].Refusals), before.Version, before.State)
	}

	if op := opState(t, h, a.Claim); op.State != durable.StateRunning {
		t.Fatalf("operation after the refused change = %s, want running", op.State)
	}
}
