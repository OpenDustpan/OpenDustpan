package jobtest

import (
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
)

// operationPage is the page size of the operation lists of the cancel cases.
const operationPage = 10

// queuedAfterPlan stores an apply job on the unit of f and finishes its plan
// phase through the claimer. The job waits in queued for its apply phase, and
// the operation of the plan phase ended succeeded.
func queuedAfterPlan(t *testing.T, h Harness, f fixture) job.Job {
	t.Helper()

	j := dispatched(t, h, f, plannedJob{unit: "", op: job.OperationApply, steps: nil})
	a := claim(t, h, runnerOne, time.Minute, runnerKind(&j))

	endSteps(t, h, &a)

	if err := h.Claimer.Finish(t.Context(), a.Claim, job.Outcome{Succeeded: true, Message: ""}); err != nil {
		t.Fatalf("Finish of the plan phase = %v", err)
	}

	got := jobOf(t, h, j.ID)
	if got.State != job.StateQueued || got.Current != 1 || got.Phases[1].Operation != "" {
		t.Fatalf("job after its plan phase = %s at phase %d, operation %q; want queued at phase 1 with none",
			got.State, got.Current, got.Phases[1].Operation)
	}

	return got
}

// planOperation returns the durable operation of the first phase of j.
func planOperation(t *testing.T, h Harness, j *job.Job) durable.Operation {
	t.Helper()

	op, err := h.Durable.Get(t.Context(), durable.ID(j.Phases[0].Operation))
	if err != nil {
		t.Fatalf("read the operation of the first phase = %v", err)
	}

	return op
}

// checkCanceledAfterPlan cancels j, which waits after its plan phase. The
// cancel ends the job at once, starts no operation, and leaves the operation
// of the plan phase as it ended.
func checkCanceledAfterPlan(t *testing.T, h Harness, f fixture, j *job.Job) {
	t.Helper()

	got := cancelJob(t, h, f, j.ID)
	if got.State != job.StateCanceled || got.Phases[1].Operation != "" {
		t.Fatalf("cancel in %s = %s, operation %q; want canceled with no operation for the apply phase", j.State,
			got.State, got.Phases[1].Operation)
	}

	if op := planOperation(t, h, j); op.State != durable.StateSucceeded || op.CancelRequested {
		t.Fatalf("operation of the plan phase = %s, cancel %v; want succeeded with no cancel request", op.State,
			op.CancelRequested)
	}

	ops, err := h.Durable.List(t.Context(), durable.Filter{Kind: runnerKind(j), States: nil, Limit: operationPage})
	if err != nil || len(ops) != 1 {
		t.Fatalf("runner operations after the cancel = %d, %v; want only the one of the plan phase", len(ops), err)
	}
}

func testCancelQueuedAfterPlan(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := queuedAfterPlan(t, h, f)
	checkCanceledAfterPlan(t, h, f, &j)
}

func testCancelAwaitingApproval(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := queuedAfterPlan(t, h, f)

	j = apply(t, h, f, change(&j, job.EventNeedApproval))
	if j.State != job.StateAwaitingApproval {
		t.Fatalf("job before the cancel = %s, want awaiting-approval", j.State)
	}

	checkCanceledAfterPlan(t, h, f, &j)
}

// testCancelBetweenClaims checks a cancel after a runner claimed the operation
// and before the job moved to running. The job ends at once. The operation
// gets the cancel request, and the claim after the expiry ends it canceled.
func testCancelBetweenClaims(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := runApplyPhase(t, h, f)
	held := claimOp(t, h, runnerOne, runnerKind(&j), longRenew)

	// Extend refuses a claim with a requested cancel, so the lease gets short
	// before the cancel.
	shortenOp(t, h, held.Claim)

	if got := cancelJob(t, h, f, j.ID); got.State != job.StateCanceled {
		t.Fatalf("cancel of a dispatched job with a claimed operation = %s, want canceled", got.State)
	}

	op := planOperation(t, h, &j)
	if op.State != durable.StateRunning || !op.CancelRequested {
		t.Fatalf("operation after the cancel = %s, cancel %v; want running with a cancel request", op.State,
			op.CancelRequested)
	}

	pause(t, time.Until(op.Claim.ExpiresAt)+lapses*pollEvery)
	noWork(t, h, runnerTwo, runnerKind(&j), "after the claim of a canceled job expired")
	assertState(t, h, j.ID, job.StateCanceled)

	if op := planOperation(t, h, &j); op.State != durable.StateCanceled {
		t.Fatalf("operation after the next claim = %s, want canceled", op.State)
	}
}

// testDamagedCancelKeepsOperation checks that the cancel of a damaged job
// changes only the row of the job.
func testDamagedCancelKeepsOperation(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := runApplyPhase(t, h, f)
	before := planOperation(t, h, &j)

	damage(t, h, j.ID)

	entries := []audit.Entry{entry(f.unit, job.ActionJobCancel)}
	if _, err := h.Jobs.CancelDamaged(t.Context(), j.ID, f.fence, entries); err != nil {
		t.Fatalf("CancelDamaged = %v", err)
	}

	checkPage(t, listPage(t, h, stateFilter(f.fence.Namespace, job.StateCanceled)), nil, j.ID)

	after := planOperation(t, h, &j)
	if before.State != durable.StatePending || after.State != before.State || after.CancelRequested {
		t.Fatalf("operation = %s before and %s after, cancel %v; want pending with no cancel request",
			before.State, after.State, after.CancelRequested)
	}
}

// testDeliveredFinishCancel checks a deliver phase that finishes during a
// cancel. The commit cannot be undone, so the job waits for the state version,
// and its operation ends canceled. The end of the phase does not change that: the executor
// can also report a failure, give back its claim or lose it after the delivery.
func testDeliveredFinishCancel(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)

	for _, d := range []job.Delivery{job.DeliveryDirectPush, job.DeliveryReviewRequest} {
		for _, end := range []pushEnd{pushDone, pushFailed, pushGivenBack, pushRefused, pushLost} {
			checkDeliveredCancel(t, h, f, deliveredCancel{delivery: d, end: end})
		}
	}
}

// deliveredCancel is one case of testDeliveredFinishCancel.
type deliveredCancel struct {
	delivery job.Delivery
	end      pushEnd
}

// checkDeliveredCancel checks a job that recorded its delivery during a cancel and whose
// phase then ends with tc.end.
func checkDeliveredCancel(t *testing.T, h RecorderHarness, f fixture, tc deliveredCancel) {
	t.Helper()

	end := tc.end

	unit, err := h.Domain.CreateUnit(
		t.Context(),
		f.fence,
		"opentofu",
		strings.ReplaceAll(string(tc.delivery)+"-"+string(end), " ", "-"),
	)
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}

	writeBack(t, h.Harness, f, unit, tc.delivery)
	a := claimOf(t, h.Harness, runnerOne, longRenew, job.KindWriteBack)

	// A cancel refuses a new lease, so the claim that expires gets its short lease before it.
	if end != pushLost {
		cancelWithReason(t, h.Harness, f, a.Claim.Job)
	}

	if err = h.Recorder.Delivered(t.Context(), a.Claim, delivered(commitDef, tc.delivery)); err != nil {
		t.Fatalf("%s: Delivered = %v", end, err)
	}

	if end == pushLost {
		shorten(t, h.Harness, a)
		cancelWithReason(t, h.Harness, f, a.Claim.Job)
	}

	endPush(t, h, a, end)

	// The commit is in git, so the job does not say that somebody canceled it.
	got := jobOf(t, h.Harness, a.Claim.Job)
	if got.State != job.StateAwaitingState || got.Reason != "" || got.Delivery == nil ||
		got.Delivery.Commit != commitDef {
		t.Fatalf("%s: job after a delivery during a cancel = %s, %q, %+v; want awaiting-state with the commit "+
			"and no reason", end, got.State, got.Reason, got.Delivery)
	}

	if op := opState(t, h.Harness, a.Claim); op.State != durable.StateCanceled {
		t.Fatalf("%s: operation of the deliver phase = %s, want canceled", end, op.State)
	}

	watched := followUp(t, h.Harness, got.ID, job.KindReviewWatch)
	if watched != (tc.delivery == job.DeliveryReviewRequest) {
		t.Fatalf("%s: the watch of the review request of a %s exists: %t", end, tc.delivery, watched)
	}
}
