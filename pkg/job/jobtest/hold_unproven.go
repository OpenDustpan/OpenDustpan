//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package jobtest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/job"
)

// testUnprovenLoss keeps proof of success separate from evidence that the
// launcher lost its lease. The runner has begun but not ended a changing step.
func testUnprovenLoss(t *testing.T, h heldHarness) {
	t.Helper()
	f := setUp(t, h.Harness)
	j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationRefresh, steps: changeSteps()})
	a := claim(t, h.Harness, runnerOne, longRenew, runnerKind(&j))
	runSteps(t, h.RecorderHarness, &a, noEnd)
	before := jobOf(t, h.Harness, j.ID)
	r := openingRecords{unit: j.Spec.Unit, id: string(j.ID), code: ""}
	result := job.Outcome{Succeeded: true, LeaseLost: false, Message: "", ResourcesLeft: nil}
	if err := h.Claimer.Finish(t.Context(), a.Claim, result); !errors.Is(err, job.ErrUnprovenSuccess) {
		t.Fatalf("unproven success: %v", err)
	}
	result.LeaseLost = true
	checkStaleLoss(t, h, a.Claim, result)
	r.check(t, &h.Harness)
	checkLossRollback(t, h, a.Claim, result, &r)
	for range 2 {
		if err := h.Claimer.Finish(t.Context(), a.Claim, result); !errors.Is(err, job.ErrUnprovenSuccess) {
			t.Fatalf("unproven success with lease loss: %v", err)
		}
	}
	after := jobOf(t, h.Harness, j.ID)
	if after.Version != before.Version || after.State != job.StateRunning {
		t.Fatal("the unsupported result changed the job")
	}
	r.code = string(changehold.OpenLeaseLost)
	r.check(t, &h.Harness)
	checkLossResult(t, h, &a, &r)
}

func checkLossResult(t *testing.T, h heldHarness, a *job.Assignment, r *openingRecords) {
	t.Helper()
	reader, ok := h.Jobs.(changehold.JobReader)
	if !ok {
		t.Fatal("no job hold reader")
	}
	got, err := reader.JobChangeHold(t.Context(), r.unit.UnitID(), r.id)
	if err != nil || got.Reason != changehold.OpenLeaseLost || got.AcceptedOutcome != "" {
		t.Fatalf("unproven result: %+v, %v", got, err)
	}
	mustEnd(t, h.RecorderHarness, a, stepApply, 0)
	finishPhase(t, h.RecorderHarness, a, true, false)
	r.check(t, &h.Harness)
	got, err = reader.JobChangeHold(t.Context(), r.unit.UnitID(), r.id)
	if err != nil || got.Reason != changehold.OpenLeaseLost || got.AcceptedOutcome != string(job.StateSucceeded) {
		t.Fatalf("late proven result: %+v, %v", got, err)
	}
}

func checkStaleLoss(t *testing.T, h heldHarness, pc job.PhaseClaim, o job.Outcome) {
	t.Helper()
	for _, change := range []func(*job.PhaseClaim){
		func(c *job.PhaseClaim) { c.Claim.Token++ },
		func(c *job.PhaseClaim) { c.Phase++ },
		func(c *job.PhaseClaim) { c.Fence.FailoverVersion++ },
		func(c *job.PhaseClaim) { c.Claim.Owner = runnerTwo },
		func(c *job.PhaseClaim) { c.Claim.Operation += "-wrong" },
	} {
		wrong := pc
		change(&wrong)
		if err := h.Claimer.Finish(t.Context(), wrong, o); err == nil {
			t.Fatal("accepted a different attempt")
		}
	}
}

func checkLossRollback(t *testing.T, h heldHarness, pc job.PhaseClaim, o job.Outcome, r *openingRecords) {
	t.Helper()
	for _, table := range []string{"notifications", "audit_entries"} {
		h.Exec(t, "ALTER TABLE "+table+" RENAME TO opening_fault")
		err := h.Claimer.Finish(t.Context(), pc, o)
		h.Exec(t, "ALTER TABLE opening_fault RENAME TO "+table)
		if err == nil || errors.Is(err, job.ErrUnprovenSuccess) {
			t.Fatalf("missing %s: %v", table, err)
		}
		r.check(t, &h.Harness)
	}
}

// testWrongLossAttempt separates the claim on the operation from the one
// recorded in the hold, then tries the original claim after it expires.
func testWrongLossAttempt(t *testing.T, h heldHarness) {
	t.Helper()
	f := setUp(t, h.Harness)
	j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationRefresh, steps: changeSteps()})
	a := claim(t, h.Harness, runnerOne, longRenew, runnerKind(&j))
	runSteps(t, h.RecorderHarness, &a, noEnd)
	r := openingRecords{unit: j.Spec.Unit, id: string(j.ID), code: ""}
	result := job.Outcome{Succeeded: true, LeaseLost: true, Message: "", ResourcesLeft: nil}
	refuse := func() {
		t.Helper()
		if err := h.Claimer.Finish(t.Context(), a.Claim, result); !errors.Is(err, job.ErrClaimLost) {
			t.Fatalf("unrelated lease loss: %v", err)
		}
		r.check(t, &h.Harness)
	}
	h.Exec(t, "UPDATE change_holds SET claim_token=claim_token+1")
	refuse()
	h.Exec(t, "UPDATE change_holds SET claim_token=claim_token-1")
	lapse(t, h.Harness, &a)
	refuse()
}
