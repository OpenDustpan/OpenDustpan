package jobtest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
)

// claimStop is a stop of the changes of a unit: a freeze or a manual lock.
type claimStop struct {
	name string
	wait job.WaitReason
	// refusal is the error of a dispatch while the stop is active.
	refusal error
	// start starts the stop and returns the function that ends it.
	start func(t *testing.T, h Harness, f fixture) func()
}

func claimStops() []claimStop {
	return []claimStop{
		{"freeze", job.WaitFrozen, job.ErrFrozen, func(t *testing.T, h Harness, f fixture) func() {
			t.Helper()

			fr := freeze(t, h, f)

			return func() {
				e := entry(f.unit, job.ActionNamespaceManageFreezes)
				if err := h.Freezes.EndFreeze(t.Context(), fr.ID, "bo", f.fence, e); err != nil {
					t.Fatalf("EndFreeze = %v", err)
				}
			}
		}},
		{"lock", job.WaitLocked, job.ErrLocked, func(t *testing.T, h Harness, f fixture) func() {
			t.Helper()
			lockUnit(t, h, f)

			return func() { unlockUnit(t, h, f) }
		}},
	}
}

// secondClaim is the count of claims of a phase after its takeover, and the least
// token of that claim.
const secondClaim = 2

// testClaimHeld checks that a stop that starts between the dispatch and the
// claim gives the runner no phase, and that the phase runs one time after it.
func testClaimHeld(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for _, tc := range claimStops() {
		j := dispatched(t, h, f, plannedJob{unit: "", op: job.OperationRefresh, steps: changeSteps()})
		kind := runnerKind(&j)
		end := tc.start(t, h, f)

		// The second poll finds no operation: the held phase left the queue.
		for range 2 {
			claimsNothing(t, h, runnerOne, kind)
		}

		held := checkHeld(t, h, &j, tc, 1)
		checkHoldEntry(t, h, f, &held)

		if _, err := h.Jobs.Apply(t.Context(), dispatch(&held), f.fence, nil); !errors.Is(err, tc.refusal) {
			t.Fatalf("%s: dispatch = %v, want %v", tc.name, err, tc.refusal)
		}

		if res := runReconcile(t, h, 0); res.Waiting != 1 || res.Dispatched != 0 {
			t.Fatalf("%s: reconcile = %+v; want one job that waits", tc.name, res)
		}

		end()

		if res := runReconcile(t, h, 0); res.Dispatched != 1 {
			t.Fatalf("%s: reconcile after the stop = %+v; want one dispatch", tc.name, res)
		}

		checkRunsAgain(t, h, &j, tc)
		cancelJob(t, h, f, j.ID)
	}
}

// checkRunsAgain checks that a runner gets the job j after the stop tc, with a
// later token, and gives it back.
func checkRunsAgain(t *testing.T, h Harness, j *job.Job, tc claimStop) {
	t.Helper()

	a := claimOf(t, h, runnerOne, longRenew, runnerKind(j))
	if p := &a.Job.Phases[0]; a.Job.ID != j.ID || p.Claims != secondClaim || p.HeldToken != 0 ||
		a.Claim.Claim.Token < secondClaim {
		t.Fatalf("%s: claim after the stop = %s, phase %+v, token %d; want the job, 2 claims, a later token",
			tc.name, a.Job.ID, p, a.Claim.Claim.Token)
	}

	if err := h.Claimer.Release(t.Context(), a.Claim, job.ReleaseGiveBack); err != nil {
		t.Fatalf("%s: Release = %v", tc.name, err)
	}
}

// claimsNothing checks that the claimer gives owner no phase of kind.
func claimsNothing(t *testing.T, h Harness, owner string, kind durable.Kind) {
	t.Helper()

	a, err := h.Claimer.Claim(t.Context(), request(owner, longRenew, kind))
	if !errors.Is(err, durable.ErrNoWork) {
		t.Fatalf("Claim of %s = %s, %v; want ErrNoWork", owner, a.Job.ID, err)
	}
}

// checkHeld checks that the job j waits for tc after claims claims.
func checkHeld(t *testing.T, h Harness, j *job.Job, tc claimStop, claims int) job.Job {
	t.Helper()

	got := jobOf(t, h, j.ID)

	p := &got.Phases[got.Current]
	if got.State != job.StateQueued || got.Wait != tc.wait || p.Claims != claims || p.Operation != "" ||
		p.Executor != "" || p.HeldToken == 0 || !p.StartedAt.IsZero() {
		t.Fatalf(
			"%s: job = %s, wait %q, phase %+v; want queued, wait %q, %d claims, no operation, no executor and no start",
			tc.name,
			got.State,
			got.Wait,
			p,
			tc.wait,
			claims,
		)
	}

	return got
}

// checkHoldEntry checks that the job j has one entry of a refused claim.
func checkHoldEntry(t *testing.T, h Harness, f fixture, j *job.Job) {
	t.Helper()

	denied := 0

	entries := claimEntriesOf(t, h, f)
	for i := range entries {
		e := &entries[i]
		if e.JobID == string(j.ID) && e.Outcome == audit.OutcomeDenied && e.Reason != "" && e.Subject == runnerOne {
			denied++
		}
	}

	if denied != 1 {
		t.Fatalf("job %s has %d entries of a refused claim, want 1", j.ID, denied)
	}
}

// testClaimHoldPasses checks the claims that a stop does not hold: a plan phase
// changes nothing, and the break-glass of the start names the active freeze.
func testClaimHoldPasses(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	plan := dispatched(t, h, f, plannedJob{unit: "", op: job.OperationPlan, steps: nil})
	fr := freeze(t, h, f)

	withGlass := newJob(f.unit, job.OperationRefresh, "")
	withGlass.BreakGlass = &job.BreakGlass{Reason: breakGlassReason, Freeze: fr.ID}
	glass := create(t, h, f, withGlass, dispatchOf(withGlass))

	if a := claimOf(t, h, runnerOne, longRenew, runnerKind(&glass)); a.Job.ID != plan.ID {
		t.Fatalf("first claim in a freeze = %s, want the plan job %s", a.Job.ID, plan.ID)
	}

	if a := claimOf(t, h, runnerOne, longRenew, runnerKind(&glass)); a.Job.ID != glass.ID {
		t.Fatalf("second claim in a freeze = %s, want the job with the break-glass %s", a.Job.ID, glass.ID)
	}
}

// testClaimHoldTakeover checks a takeover during a stop: the phase waits when no
// claim began a change, and it fails when one did.
func testClaimHoldTakeover(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for i, step := range []string{stepPrepare, stepApply} {
		j := dispatched(t, h, f, plannedJob{unit: unitName(i), op: job.OperationRefresh, steps: changeSteps()})
		unit := fixture{fence: f.fence, unit: j.Spec.Unit}
		a := claimOf(t, h, runnerOne, longRenew, runnerKind(&j))

		if err := h.Domain.RecordStepBegin(t.Context(), a.Claim, begun(a, step)); err != nil {
			t.Fatalf("RecordStepBegin(%s) = %v", step, err)
		}

		lockUnit(t, h, unit)
		lapse(t, h, a)

		claimsNothing(t, h, "runner-2", runnerKind(&j))

		if step == stepApply {
			assertState(t, h, j.ID, job.StateFailed)

			continue
		}

		held := checkHeld(t, h, &j, claimStops()[1], secondClaim)
		unlockUnit(t, h, unit)
		apply(t, h, unit, dispatch(&held))

		again := claimOf(t, h, "runner-2", longRenew, runnerKind(&j))
		if again.Job.ID != j.ID || again.Claim.Claim.Token <= a.Claim.Claim.Token {
			t.Fatalf("claim after the lock = %s with token %d, want %s and a token after %d",
				again.Job.ID, again.Claim.Claim.Token, j.ID, a.Claim.Claim.Token)
		}
	}
}

// testClaimHoldDeliver checks the takeover of a deliver phase during a lock. The
// phase waits before its commit. After the commit began, the next executor must
// get the phase, because only it can find the commit.
func testClaimHoldDeliver(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for i, commit := range []bool{false, true} {
		stored := deliverJob(t, h, f, unitName(i))
		at := fixture{fence: f.fence, unit: stored.Spec.Unit}
		a := claimOf(t, h, "instance-a", longRenew, job.KindWriteBack)

		if commit {
			record(t, h, a, begun(a, job.WriteBackStepCommit))
		}

		lockUnit(t, h, at)
		lapse(t, h, a)

		b, err := h.Claimer.Claim(t.Context(), request("instance-b", longRenew, job.KindWriteBack))
		if commit {
			if err != nil || b.Job.ID != stored.ID || !job.NeedsCommitLookup(&b.Job.Phases[0]) {
				t.Fatalf(
					"takeover after the commit began = %s, %v; want job %s with a lookup",
					b.Job.ID,
					err,
					stored.ID,
				)
			}

			continue
		}

		if !errors.Is(err, durable.ErrNoWork) {
			t.Fatalf("takeover before the commit = %s, %v; want ErrNoWork", b.Job.ID, err)
		}

		checkHeld(t, h, &stored, claimStops()[1], secondClaim)
	}
}

// testClaimUnitGone checks that a claim fails the job whose unit left the
// inventory after the dispatch: no lock can be read, and the unit does not come
// back.
func testClaimUnitGone(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := dispatched(t, h, f, plannedJob{unit: "", op: job.OperationRefresh, steps: changeSteps()})

	if err := h.Domain.RemoveUnit(t.Context(), f.fence, f.unit); err != nil {
		t.Fatalf("RemoveUnit = %v", err)
	}

	claimsNothing(t, h, runnerOne, runnerKind(&j))

	got := jobOf(t, h, j.ID)
	if got.State != job.StateFailed || got.Reason == "" {
		t.Fatalf("job = %s, reason %q; want failed with a reason", got.State, got.Reason)
	}

	checkHoldEntry(t, h, f, &got)
}

// testClaimHoldHostile sends holds that no claimer sends straight to the store.
func testClaimHoldHostile(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for i, tc := range []struct {
		name string
		op   job.Operation
		step string
		kind job.EndKind
	}{
		{"a plan phase", job.OperationPlan, "", job.EndComplete},
		{"no end", job.OperationRefresh, "", ""},
		{"an end that keeps the operation in the queue", job.OperationRefresh, "", job.EndRelease},
		{"a claim that began a change", job.OperationRefresh, stepApply, job.EndComplete},
	} {
		j := dispatched(t, h, f, plannedJob{unit: unitName(i), op: tc.op, steps: changeSteps()})
		a := claimOf(t, h, runnerOne, longRenew, runnerKind(&j))

		if tc.step != "" {
			if err := h.Domain.RecordStepBegin(t.Context(), a.Claim, begun(a, tc.step)); err != nil {
				t.Fatalf("RecordStepBegin = %v", err)
			}
		}

		cur := jobOf(t, h, j.ID)
		c := change(&cur, job.EventHold)
		c.Wait = job.WaitLocked

		if tc.kind != "" {
			c.End = &job.OperationEnd{
				Claim:         a.Claim.Claim,
				Kind:          tc.kind,
				Reported:      false,
				LeaseLost:     false,
				Refusal:       "",
				Delay:         0,
				Avoid:         nil,
				Failure:       durable.Failure{Message: "", Final: false, RetryAfter: 0},
				UnstoredState: nil,
				NoPush:        "",
			}
		}

		if _, err := h.Jobs.Apply(t.Context(), c, f.fence, nil); !errors.Is(err, job.ErrInvalid) {
			t.Fatalf("hold of %s = %v, want ErrInvalid", tc.name, err)
		}

		assertState(t, h, j.ID, job.StateRunning)
	}
}
