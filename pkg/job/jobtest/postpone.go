package jobtest

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const (
	// shortWait is a wait that a case waits for.
	shortWait = time.Second
	// longWait is a wait that outlasts the case.
	longWait = 30 * time.Minute
)

func testPostpone(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := deliverJob(t, h, f, unitName(0))
	a := claim(t, h, runnerOne, time.Minute, job.KindWriteBack)

	if err := h.Claimer.Postpone(t.Context(), a.Claim, shortWait, job.WaitGitHostBudget); err != nil {
		t.Fatalf("Postpone = %v", err)
	}

	got := jobOf(t, h, j.ID)
	if got.State != job.StateDispatched || got.Wait != job.WaitGitHostBudget || got.Phases[0].Waits != 1 {
		t.Fatalf("postponed job = %s, wait %q, %d waits; want dispatched, %q, 1", got.State, got.Wait,
			got.Phases[0].Waits, job.WaitGitHostBudget)
	}

	op := opState(t, h, a.Claim)
	if gap := op.NotBefore.Sub(op.UpdatedAt); op.State != durable.StatePending || gap != shortWait {
		t.Fatalf("postponed operation = %s, %s after its update; want pending, %s", op.State, gap, shortWait)
	}

	b, err := claimAgain(t, h, runnerTwo, job.KindWriteBack)
	if err != nil {
		t.Fatalf("claim after the wait = %v", err)
	}

	// No commit began, so the claim after a wait needs no search for one.
	if p := &b.Job.Phases[0]; b.Job.Wait != job.WaitNone || p.Claims != 2 || p.Waits != 1 || job.NeedsCommitLookup(p) {
		t.Fatalf("claim after the wait = wait %q, %d claims, %d waits; want none, 2, 1 and no lookup", b.Job.Wait,
			p.Claims, p.Waits)
	}
}

// testPostponeBegun postpones a phase whose commit began. The next claim needs
// the search for the commit, and a person can cancel the job while it waits.
func testPostponeBegun(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := deliverJob(t, h, f, unitName(0))
	a := claim(t, h, runnerOne, time.Minute, job.KindWriteBack)
	record(t, h, &a, begun(&a, job.WriteBackStepCommit))

	if err := h.Claimer.Postpone(t.Context(), a.Claim, longWait, job.WaitGitHostBudget); err != nil {
		t.Fatalf("Postpone = %v", err)
	}

	noWork(t, h, runnerOne, job.KindWriteBack, "before the wait ended")

	got := jobOf(t, h, j.ID)
	if got.Phases[0].Waits != 1 || !job.NeedsCommitLookup(&got.Phases[0]) {
		t.Fatalf("job after the wait = %d waits, want 1 and a lookup", got.Phases[0].Waits)
	}

	if got = cancelJob(t, h, f, j.ID); got.State != job.StateFailed || got.Wait != job.WaitNone {
		t.Fatalf("cancel of a job that waits after its commit began = %s, wait %q; want failed", got.State, got.Wait)
	}
}

func testPostponeCancel(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := deliverJob(t, h, f, unitName(0))
	a := claim(t, h, runnerOne, time.Minute, job.KindWriteBack)

	cancelJob(t, h, f, j.ID)

	if err := h.Claimer.Postpone(t.Context(), a.Claim, longWait, job.WaitGitHostBudget); err != nil {
		t.Fatalf("Postpone during a cancel = %v", err)
	}

	got, op := jobOf(t, h, j.ID), opState(t, h, a.Claim)
	if got.State != job.StateCanceled || got.Phases[0].Waits != 0 || op.State != durable.StateCanceled {
		t.Fatalf("after a wait during a cancel: job %s, %d waits, operation %s; want canceled and 0", got.State,
			got.Phases[0].Waits, op.State)
	}
}

// beginPush records that the holder of pc begins its push.
func beginPush(t *testing.T, rh RecorderHarness, pc job.PhaseClaim) {
	t.Helper()

	in := job.DeliveryIntent{Branch: "main", Changes: someChanges}
	if err := rh.Recorder.BeginCommit(t.Context(), pc, in); err != nil {
		t.Fatalf("BeginCommit = %v", err)
	}
}

// testPostponeGate saves a gate while a direct push waits. The refused claim
// ends the job, and its reason says that the commit can be on the branch.
func testPostponeGate(t *testing.T, rh RecorderHarness) {
	t.Helper()

	h := rh.Harness
	f := setUp(t, h)
	guard := &switchGates{mu: sync.Mutex{}, enforced: nil, err: nil, missing: nil, asked: nil}
	c := job.NewClaimer(h.Jobs, h.Durable, h.Namespaces, guard)

	// The last refusal comes from a claimer with no guard.
	for i, begins := range []bool{false, true, true} {
		guard.set(nil, nil)

		refuses, reason := c, "no-pushes at state.write"
		if i > 1 {
			refuses = job.NewClaimer(h.Jobs, h.Durable, h.Namespaces, nil)
			reason = "the server has no gate guard"
		}

		j := deliverJob(t, h, f, unitName(i))

		a, err := c.Claim(t.Context(), request(runnerOne, time.Minute, job.KindWriteBack))
		if err != nil {
			t.Fatalf("Claim = %v", err)
		}

		if begins {
			beginPush(t, rh, a.Claim)
		}

		if err = c.Postpone(t.Context(), a.Claim, time.Millisecond, job.WaitGitHostBudget); err != nil {
			t.Fatalf("Postpone = %v", err)
		}

		guard.set([]job.EnforcedGate{gateAt("no-pushes", "state.write")}, nil)
		pause(t, pollEvery)

		_, err = refuses.Claim(t.Context(), request(runnerTwo, time.Minute, job.KindWriteBack))
		if !errors.Is(err, durable.ErrNoWork) {
			t.Fatalf("Claim behind the gate = %v, want durable.ErrNoWork", err)
		}

		got := jobOf(t, h, j.ID)
		if got.State != job.StateFailed || !strings.Contains(got.Reason, reason) ||
			strings.Contains(got.Reason, job.TrailerJob+": "+string(j.ID)) != begins {
			t.Errorf(
				"push began %t: job = %s, reason %q; want failed by the gate, and the trailer only after the begin",
				begins,
				got.State,
				got.Reason,
			)
		}
	}
}

// testManyGates refuses jobs whose push began, with gates that one reason cannot
// name or that the audit log refuses. The refusal ends the job, so the job of
// another unit behind it runs.
func testManyGates(t *testing.T, rh RecorderHarness) {
	t.Helper()

	const longestID, many = 63, 200

	long := gateAt(strings.Repeat("g", longestID), "state.write")
	hugeScope, badScope := long, long
	hugeScope.Scope = strings.Repeat("s", audit.MaxReasonLen)
	badScope.Scope = "\x00"

	h, units := rh.Harness, 0
	f := setUp(t, h)

	for i, gates := range [][]job.EnforcedGate{
		{long, long}, slices.Repeat([]job.EnforcedGate{long}, many), {hugeScope}, {badScope},
	} {
		guard := &switchGates{mu: sync.Mutex{}, enforced: nil, err: nil, missing: nil, asked: nil}
		c := job.NewClaimer(h.Jobs, h.Durable, h.Namespaces, guard)
		req := request(runnerOne, time.Minute, job.KindWriteBack)
		first := deliverJob(t, h, f, unitName(units))

		a, err := c.Claim(t.Context(), req)
		if err != nil {
			t.Fatalf("case %d: Claim = %v", i, err)
		}

		err = errors.Join(rh.Recorder.BeginCommit(t.Context(), a.Claim, intentOf(&a)),
			c.Postpone(t.Context(), a.Claim, time.Millisecond, job.WaitGitHostBudget))
		if err != nil {
			t.Fatalf("case %d: begin and postpone = %v", i, err)
		}

		pause(t, pollEvery)
		guard.set(gates, nil)

		_, err = c.Claim(t.Context(), req)

		got := jobOf(t, h, first.ID)
		if !errors.Is(err, durable.ErrNoWork) || got.State != job.StateFailed ||
			audit.ValidateReason(got.Reason) != nil || !strings.HasPrefix(got.Reason, "the claim is refused: ") ||
			!strings.Contains(got.Reason, job.TrailerJob+": "+string(first.ID)) {
			t.Fatalf("case %d: Claim = %v, job = %s, reason %q; want failed by the gates with the trailer", i, err,
				got.State, got.Reason)
		}

		guard.set(nil, nil)

		next := deliverJob(t, h, f, unitName(units+1))

		b, err := c.Claim(t.Context(), req)
		if err != nil || b.Job.ID != next.ID {
			t.Fatalf("case %d: next Claim = %s, %v; want job %s", i, b.Job.ID, err, next.ID)
		}

		units += 2
	}
}

// testPostponeRoundsUp waits for a part of a millisecond. A store that keeps
// milliseconds rounds it up.
func testPostponeRoundsUp(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	deliverJob(t, h, f, unitName(0))
	a := claim(t, h, runnerOne, time.Minute, job.KindWriteBack)

	const d = 1500 * time.Microsecond
	if err := h.Claimer.Postpone(t.Context(), a.Claim, d, job.WaitGitHostBudget); err != nil {
		t.Fatalf("Postpone = %v", err)
	}

	op := opState(t, h, a.Claim)
	if gap := op.NotBefore.Sub(op.UpdatedAt); gap < d || gap > 2*time.Millisecond {
		t.Errorf("wait = %s, want at least %s and at most 2ms", gap, d)
	}
}

// testDelayedReleaseCanceled gives the store a delayed release of a job that a
// person canceled. The claimer asks for no delay then, and the store does not
// rely on it.
func testDelayedReleaseCanceled(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := deliverJob(t, h, f, unitName(0))
	a := claim(t, h, runnerOne, time.Minute, job.KindWriteBack)
	cancelJob(t, h, f, j.ID)

	cur := jobOf(t, h, j.ID)
	c := change(&cur, job.EventRelease)
	c.End = endOf(a.Claim, job.EndRelease)
	c.End.Delay = longWait
	apply(t, h, f, c)

	op := opState(t, h, a.Claim)
	if op.State != durable.StateCanceled || op.NotBefore.After(op.UpdatedAt) {
		t.Errorf("operation = %s, not before %s, updated %s; want canceled with no delay", op.State, op.NotBefore,
			op.UpdatedAt)
	}
}

func testPostponeRefused(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	deliver := deliverJob(t, h, f, unitName(0))
	plan := dispatched(t, h, f, plannedJob{unit: unitName(1), op: job.OperationPlan, steps: nil})
	a := claim(t, h, runnerOne, longRenew, job.KindWriteBack)
	b := claim(t, h, runnerOne, longRenew, runnerKind(&plan))

	lost := a.Claim
	lost.Claim.Token++

	unknown := a.Claim
	unknown.Job = "job-unknown"

	refuse := func(name string, c job.PhaseClaim, d time.Duration, why job.WaitReason, want error) {
		t.Helper()

		if err := h.Claimer.Postpone(t.Context(), c, d, why); !errors.Is(err, want) {
			t.Errorf("%s: Postpone = %v, want %v", name, err, want)
		}
	}

	refuse("no wait", a.Claim, 0, job.WaitGitHostBudget, job.ErrInvalid)
	refuse("a negative wait", a.Claim, -time.Second, job.WaitGitHostBudget, job.ErrInvalid)
	refuse("a wait above the limit", a.Claim, job.MaxPostpone+1, job.WaitGitHostBudget, job.ErrInvalid)
	// The claimer refuses the wait itself, before it reads the job.
	refuse(
		"a wait above the limit of an unknown job",
		unknown,
		job.MaxPostpone+1,
		job.WaitGitHostBudget,
		job.ErrInvalid,
	)
	refuse("no reason", a.Claim, time.Second, job.WaitNone, job.ErrInvalid)
	refuse("the reason of a queued job", a.Claim, time.Second, job.WaitLocked, job.ErrInvalid)
	refuse("a phase of a runner", b.Claim, time.Second, job.WaitGitHostBudget, job.ErrInvalid)
	refuse("a claim that is not live", lost, time.Second, job.WaitGitHostBudget, job.ErrClaimLost)

	if _, err := h.Domain.BumpFence(t.Context(), f.fence); err != nil {
		t.Fatalf("BumpFence = %v", err)
	}

	refuse("a stale fence", a.Claim, time.Second, job.WaitGitHostBudget, namespace.ErrFenced)

	for _, id := range []job.ID{deliver.ID, plan.ID} {
		if got := jobOf(t, h, id); got.State != job.StateRunning || got.Phases[0].Waits != 0 {
			t.Errorf("job %s after refused waits = %s, %d waits; want running, 0", id, got.State, got.Phases[0].Waits)
		}
	}
}
