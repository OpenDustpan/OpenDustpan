package jobtest

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
)

// The reason and the pauses of the waits of the cases.
const (
	deferReason = "the claim waits: the storage does not answer"
	longPause   = time.Hour
	shortPause  = time.Millisecond
)

// deferred applies the wait c with the fence of f, and returns the job.
func deferred(t *testing.T, h Harness, f fixture, c job.Change) job.Job {
	t.Helper()

	got, err := h.Jobs.Apply(t.Context(), c, f.fence, nil)
	if err != nil {
		t.Fatalf("defer of job %s = %v", c.Job, err)
	}

	return got
}

// deferChangeOf returns a valid wait of the current phase of j.
func deferChangeOf(j *job.Job, op *durable.Operation, pause time.Duration) job.Change {
	c := change(j, job.EventDefer)
	c.Reason = deferReason
	c.End = &job.OperationEnd{
		Claim: op.Claim, Kind: job.EndFail, Refusal: "", Delay: 0, Avoid: nil, NoPush: "",
		Reported: false, LeaseLost: false, UnstoredState: nil,
		Failure: durable.Failure{Message: deferReason, Final: false, RetryAfter: pause},
	}

	return c
}

// testDefer checks that a phase that waits for its next try stays dispatched and says
// why, that the other jobs of its pool run during the pause, and that the time in the
// state goes on, so that the dispatch timeout still ends the job.
func testDefer(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	first := dispatched(t, h, f, plannedJob{unit: unitName(0), op: job.OperationRefresh, steps: changeSteps()})
	second := dispatched(t, h, f, plannedJob{unit: unitName(1), op: job.OperationRefresh, steps: changeSteps()})
	op := claimOp(t, h, runnerOne, runnerKind(&first), longRenew)

	waiting, other := first, second
	if op.ID == durable.ID(second.Phases[0].Operation) {
		waiting, other = second, first
	}

	got := deferred(t, h, f, deferChangeOf(&waiting, &op, longPause))
	if got.State != job.StateDispatched || got.Reason != deferReason ||
		!got.StateChangedAt.Equal(waiting.StateChangedAt) {
		t.Fatalf("job = %s, reason %q, in the state since %s; want dispatched, %q, %s",
			got.State, got.Reason, got.StateChangedAt, deferReason, waiting.StateChangedAt)
	}

	if a := claim(t, h, runnerTwo, longRenew, runnerKind(&first)); a.Job.ID != other.ID {
		t.Fatalf("claim during the pause = job %s, want the other job %s", a.Job.ID, other.ID)
	}

	claimsNothing(t, h, runnerOne, runnerKind(&first))
}

// testDeferEnds checks that the claim after the pause runs the phase, that the operation
// counts the failed try, and that the reason is gone.
func testDeferEnds(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := dispatched(t, h, f, plannedJob{unit: "", op: job.OperationRefresh, steps: changeSteps()})
	op := claimOp(t, h, runnerOne, runnerKind(&j), longRenew)
	deferred(t, h, f, deferChangeOf(&j, &op, shortPause))

	stored, err := h.Durable.Get(t.Context(), op.ID)
	if err != nil || stored.Failures != 1 || stored.State != durable.StatePending {
		t.Fatalf("operation = %+v, %v; want it pending with one failure", stored, err)
	}

	pause(t, shortPause+lapses*pollEvery)

	a := claim(t, h, runnerOne, longRenew, runnerKind(&j))
	if a.Job.ID != j.ID || a.Job.State != job.StateRunning || a.Job.Reason != "" {
		t.Fatalf("claim after the pause = job %s, %s, reason %q; want job %s, running, no reason",
			a.Job.ID, a.Job.State, a.Job.Reason, j.ID)
	}
}

// testDeferThenHold checks that a freeze that stops the claim after the pause replaces the
// reason of the wait, and that the reason does not come back with the next dispatch.
func testDeferThenHold(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := dispatched(t, h, f, plannedJob{unit: "", op: job.OperationRefresh, steps: changeSteps()})
	op := claimOp(t, h, runnerOne, runnerKind(&j), longRenew)
	deferred(t, h, f, deferChangeOf(&j, &op, shortPause))
	pause(t, shortPause+lapses*pollEvery)

	stop := claimStops()[0]
	end := stop.start(t, h, f)

	claimsNothing(t, h, runnerOne, runnerKind(&j))

	if got := jobOf(t, h, j.ID); got.State != job.StateQueued || got.Wait != stop.wait || got.Reason != "" {
		t.Fatalf("job = %s, wait %q, reason %q; want queued, %q, no reason", got.State, got.Wait, got.Reason, stop.wait)
	}

	end()

	if res := runReconcile(t, h, 0); res.Dispatched != 1 {
		t.Fatalf("reconcile after the freeze = %+v; want one dispatch", res)
	}

	if got := jobOf(t, h, j.ID); got.Reason != "" {
		t.Fatalf("reason after the dispatch = %q, want none", got.Reason)
	}
}

// testReplanReasonLifetime checks the reason while queued and after dispatch and claim.
func testReplanReasonLifetime(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	old := writeState(t, h, f, false)
	current := writeState(t, h, f, false)
	stale := planned(t, h, f, old, time.Time{})

	if res := runReconcile(t, h, 0); res.Replanned != 1 {
		t.Fatalf("reconcile of a job with a stale plan = %+v; want one replan", res)
	}

	if got := jobOf(t, h, stale.ID); got.State != job.StateQueued ||
		!strings.Contains(got.Reason, old) || !strings.Contains(got.Reason, current) {
		t.Fatalf("job in %s with reason %q; want queued with %s and %s", got.State, got.Reason, old, current)
	}

	if res := runReconcile(t, h, 0); res.Dispatched != 1 {
		t.Fatalf("reconcile after the replan = %+v; want one dispatch", res)
	}
	if got := jobOf(t, h, stale.ID); got.State != job.StateDispatched || got.Reason != "" {
		t.Fatalf("job in %s with reason %q; want dispatched with no reason", got.State, got.Reason)
	}

	a := claimOf(t, h, runnerOne, longRenew, runnerKind(&stale))
	if got := jobOf(t, h, stale.ID); a.Job.ID != stale.ID || got.State != job.StateRunning || got.Reason != "" {
		t.Fatalf("job = %s in %s with reason %q; want %s running with no reason",
			a.Job.ID, got.State, got.Reason, stale.ID)
	}
}

// testDeferHostile sends waits that no claimer sends straight to the store.
func testDeferHostile(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for i, tc := range []struct {
		name string
		op   job.Operation
		// began says that a step of the claim began a change.
		began bool
		edit  func(c *job.Change)
	}{
		{"an empty reason", job.OperationRefresh, false, func(c *job.Change) { c.Reason = "" }},
		{"no end", job.OperationRefresh, false, func(c *job.Change) { c.End = nil }},
		{"no pause", job.OperationRefresh, false, func(c *job.Change) { c.End.Failure.RetryAfter = 0 }},
		{"a final end", job.OperationRefresh, false, func(c *job.Change) { c.End.Failure.Final = true }},
		{"a release", job.OperationRefresh, false, func(c *job.Change) { c.End.Kind = job.EndRelease }},
		{"a refusal of the runner", job.OperationRefresh, false, func(c *job.Change) { c.End.Refusal = job.ReleaseImagePullFailed }},
		{"a plan phase", job.OperationPlan, false, func(*job.Change) {}},
		{"a change that began", job.OperationRefresh, true, func(*job.Change) {}},
	} {
		j := dispatched(t, h, f, plannedJob{unit: unitName(i), op: tc.op, steps: changeSteps()})
		a := claimOf(t, h, runnerOne, longRenew, runnerKind(&j))

		if tc.began {
			if err := h.Domain.RecordStepBegin(t.Context(), a.Claim, begun(a, stepApply)); err != nil {
				t.Fatalf("RecordStepBegin = %v", err)
			}
		}

		var op durable.Operation

		op.Claim = a.Claim.Claim
		cur := jobOf(t, h, j.ID)
		c := deferChangeOf(&cur, &op, longPause)
		tc.edit(&c)

		if _, err := h.Jobs.Apply(t.Context(), c, f.fence, nil); !errors.Is(err, job.ErrInvalid) {
			t.Fatalf("defer with %s = %v, want ErrInvalid", tc.name, err)
		}

		assertState(t, h, j.ID, job.StateRunning)
	}
}
