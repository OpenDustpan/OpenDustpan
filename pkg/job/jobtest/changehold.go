package jobtest

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/workspace"
)

const lostLeaseHold = "0/lease-lost-reported/"

// holdRow is the stored change hold of one phase, as the suite reads it.
type holdRow struct {
	Phase int
	// OpenCode is the reason code of the opening, or empty.
	OpenCode string
	// EndKind is the kind of the end, or empty.
	EndKind string
}

const missingStateReason = "no state was stored after the apply"

// String returns the row in the form that RunChangeHolds takes.
func (r holdRow) String() string {
	return fmt.Sprintf("%d/%s/%s", r.Phase, r.OpenCode, r.EndKind)
}

// holdRowStrings returns each of rows in the form that RunChangeHolds takes.
func holdRowStrings(rows []holdRow) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.String())
	}

	return out
}

// heldHarness is a harness whose units can get a hold of another job.
type heldHarness struct {
	RecorderHarness

	// Exec runs one SQL statement with no check of a port.
	Exec func(t *testing.T, statement string)
}

// holdCase is one way in which a phase ends.
type holdCase struct {
	name string
	// end runs the phase of a and ends it.
	end  func(t *testing.T, h RecorderHarness, f fixture, a *job.Assignment)
	want []holdRow
}

// RunChangeHolds tests that the begin of a step that changes resources stores a
// change hold, and that only the reported result of the phase ends it. Each
// call of newHarness returns stores on an empty database, and a function that
// returns the stored holds of a unit by phase. Each hold is a text: the number of
// the phase, the code of the opening and the kind of the end, with "/" between
// them. With an outbox, the suite also checks the opening records.
func RunChangeHolds(
	t *testing.T, newHarness func(t *testing.T) (RecorderHarness, func(t *testing.T, unitID string) []string),
	write func(*testing.T, RecorderHarness, job.PhaseClaim, identity.Object, string),
) {
	t.Helper()

	t.Run("a lease ends without a poll and the job is then damaged", func(t *testing.T) {
		t.Parallel()

		h, _ := newHarness(t)
		testHoldWithoutPoll(t, h)
	})

	t.Run("a new lock races the opening of a hold", func(t *testing.T) {
		t.Parallel()

		h, holds := newHarness(t)
		testLockDuringHoldOpening(t, h, holds)
	})

	t.Run("a wrapper claim survives the opening of a hold but a new claim is refused", func(t *testing.T) {
		t.Parallel()

		h, holds := newHarness(t)
		testWrapperClaimDuringHold(t, h, holds)
	})

	t.Run("a successful drift check keeps an open hold", func(t *testing.T) {
		t.Parallel()

		h, holds := newHarness(t)
		testDriftKeepsHold(t, h, holds)
	})

	h, holds := newHarness(t)
	f := setUp(t, h.Harness)

	for i, tc := range slices.Concat(confirmedHolds(write), openHolds(), openSuccesses()) {
		// The cases run one after the other, because each claims the next phase.
		j := dispatched(t, h.Harness, f, plannedJob{
			unit: unitName(i), op: job.OperationRefresh, steps: stepsThatMayFail(),
		})
		a := claimOf(t, h.Harness, runnerOne, time.Minute, runnerKind(&j))
		tc.end(t, h, f, a)

		j = jobOf(t, h.Harness, a.Claim.Job)
		want := holdRowStrings(tc.want)
		if got := holds(t, j.Spec.Unit.UnitID()); !slices.Equal(got, want) {
			t.Errorf("%s: holds = %v, want %v (job %s, %q)", tc.name, got, want, j.State, j.Reason)
		}

		if h.Outbox != nil {
			code := ""
			if len(tc.want) != 0 {
				code = tc.want[0].OpenCode
			}

			records := openingRecords{unit: j.Spec.Unit, id: string(j.ID), code: code}
			records.check(t, &h.Harness)
		}

		// A case that leaves its phase claimed must not give it to the next case.
		if !j.State.Terminal() {
			if err := h.Claimer.Release(t.Context(), a.Claim, job.ReleaseGiveBack); err != nil {
				t.Fatalf("%s: Release = %v", tc.name, err)
			}
		}

		if !jobOf(t, h.Harness, j.ID).State.Terminal() {
			cancelJob(t, h.Harness, f, j.ID)
		}
	}
}

// testWrapperClaimDuringHold registers a disjoint claim while the runner
// holds a claim, then opens the hold by reporting a lost lease.
func testWrapperClaimDuringHold(t *testing.T, h RecorderHarness, holds func(*testing.T, string) []string) {
	t.Helper()

	store, ok := h.Namespaces.(workspace.ClaimStore)
	if !ok {
		t.Fatal("the store has no claim port")
	}

	h.Claims = store
	f := setUp(t, h.Harness)
	j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationRefresh, steps: stepsThatMayFail()})
	a := claimOf(t, h.Harness, runnerOne, time.Minute, runnerKind(&j))
	registerJobClaim(t, h.Harness, f, j.ID, "null_resource.runner")
	runSteps(t, h, a, 0)

	if got := holds(t, f.unit.UnitID()); !slices.Equal(got, []string{"0//"}) {
		t.Fatalf("holds before registration = %v, want one live change", got)
	}

	c, e := wrapperClaim(f)
	insertClaim(t, h.Harness, f, c, e)
	finishPhase(t, h, a, true, true)

	if got := holds(t, f.unit.UnitID()); !slices.Equal(got, []string{lostLeaseHold}) {
		t.Fatalf("holds after finish = %v, want one open hold", got)
	}

	ctx := t.Context()
	r := workspace.ClaimRenewal{
		Workspace: c.WorkspaceID, ClaimID: c.ID, Principal: c.Principal,
		Now: c.StartedAt.Add(time.Minute), Lease: time.Hour,
	}
	if _, err := store.RenewClaim(ctx, f.fence, r); err != nil {
		t.Fatalf("renew existing wrapper claim: %v", err)
	}

	testDisjointClaimRefused(t, h.Harness, f)

	got := claimState(t, h.Harness, f, c.ID)
	if got.State != workspace.ClaimAccepted || !got.LeaseEndsAt.Equal(r.Now.Add(r.Lease)) {
		t.Fatalf("wrapper claim after renewal = %+v, want the accepted claim with its new lease", got)
	}
}

// testDisjointClaimRefused checks that the open hold blocks registration
// even when neither existing claim covers the requested address.
func testDisjointClaimRefused(t *testing.T, h Harness, f fixture) {
	t.Helper()

	c, e := wrapperClaim(f)
	c.ID = "clm-after"
	c.Addresses = []string{"null_resource.after"}
	e.ObjectID = c.ID
	ctx := t.Context()
	err := h.Claims.WithClaims(ctx, c.WorkspaceID, f.fence, func(tx workspace.ClaimTx) error {
		return tx.Insert(ctx, c, e)
	})
	if !errors.Is(err, changehold.ErrHeld) {
		t.Fatalf("register a new claim = %v, want ErrHeld", err)
	}

	list := claimsOf(t, h, f)
	for i := range list {
		if list[i].ID == c.ID {
			t.Fatalf("found the refused claim %s", c.ID)
		}
	}
}

// testLockDuringHoldOpening races a different holder against a runner that
// reports a lost lease. Both the live change and the open hold block the lock.
func testLockDuringHoldOpening(t *testing.T, h RecorderHarness, holds func(*testing.T, string) []string) {
	t.Helper()

	store, ok := h.Namespaces.(workspace.Store)
	if !ok {
		t.Fatal("the store has no workspace port")
	}

	f := setUp(t, h.Harness)
	j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationRefresh, steps: stepsThatMayFail()})
	a := claimOf(t, h.Harness, runnerOne, time.Minute, runnerKind(&j))
	runSteps(t, h, a, 0)

	ctx := t.Context()
	ws, err := store.GetWorkspaceByID(ctx, workspace.ID(f.unit.UnitID()))
	if err != nil {
		t.Fatalf("read workspace: %v", err)
	}

	ws.Revision++
	ws.UpdatedAt = ws.UpdatedAt.Add(time.Second)
	ws.Lock = workspace.Lock{
		LockedAt: ws.UpdatedAt, ID: "lock-new", Holder: "bob", Reason: "apply", TokenID: "tok-bob", JobID: "",
	}

	if got := holds(t, f.unit.UnitID()); !slices.Equal(got, []string{"0//"}) {
		t.Fatalf("holds before the race = %v, want one live change", got)
	}

	start := make(chan struct{})
	locked := make(chan error, 1)
	go func() {
		<-start
		locked <- store.SaveWorkspace(ctx, ws, f.fence)
	}()

	start <- struct{}{}
	result := job.Outcome{Succeeded: true, LeaseLost: true, Message: "", ResourcesLeft: nil, UnstoredState: nil}
	finishErr := h.Claimer.Finish(ctx, a.Claim, result)
	lockErr := <-locked
	if finishErr != nil {
		t.Fatalf("report lost lease: %v", finishErr)
	}

	if !errors.Is(lockErr, changehold.ErrHeld) {
		t.Fatalf("new lock = %v, want the change hold to refuse it", lockErr)
	}

	if got := holds(t, f.unit.UnitID()); !slices.Equal(got, []string{lostLeaseHold}) {
		t.Fatalf("holds = %v, want one open hold after the loss of the lease", got)
	}

	got, err := store.GetWorkspaceByID(ctx, ws.ID)
	if err != nil || got.Lock.ID != "" {
		t.Fatalf("stored lock = %q, %v, want no lock", got.Lock.ID, err)
	}
}

// testDriftKeepsHold runs a read-only refresh on the unit of a runner that
// lost its lease. The check must finish, but a changing refresh must still wait.
func testDriftKeepsHold(t *testing.T, h RecorderHarness, holds func(*testing.T, string) []string) {
	t.Helper()

	f := setUp(t, h.Harness)
	first := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationRefresh, steps: stepsThatMayFail()})
	lost := claimOf(t, h.Harness, runnerOne, time.Minute, runnerKind(&first))
	runSteps(t, h, lost, 0)
	finishPhase(t, h, lost, true, true)

	before := holds(t, f.unit.UnitID())
	if !slices.Equal(before, []string{lostLeaseHold}) {
		t.Fatalf("holds before the drift check = %v, want one open hold", before)
	}

	check := newJob(f.unit, job.OperationRefresh, "")
	check.Spec.Purpose = job.PurposeDriftCheck
	check.Spec.Steps[0].Args = []string{toolTofu, stepPlan, "-refresh-only"}
	kinds, err := job.PhasesFor(check.Spec.Executor, check.Spec.Operation, check.Spec.Purpose)
	if err != nil || !slices.Equal(kinds, []job.PhaseKind{job.PhasePlan}) {
		t.Fatalf("drift phases = %v, %v, want one plan", kinds, err)
	}

	check.Phases[0].Kind = kinds[0]
	queued := create(t, h.Harness, f, check, nil)
	ready := apply(t, h.Harness, f, dispatch(&queued))
	a := claimOf(t, h.Harness, runnerTwo, time.Minute, runnerKind(&ready))
	if a.Claim.Job != check.ID || a.Job.Spec.Purpose != job.PurposeDriftCheck {
		t.Fatalf("claim = %s (%s), want drift check %s", a.Claim.Job, a.Job.Spec.Purpose, check.ID)
	}

	mustBegin(t, h, a, stepPlan)
	mustEnd(t, h, a, stepPlan, 0)
	finishPhase(t, h, a, true, false)
	assertState(t, h.Harness, check.ID, job.StateSucceeded)

	if after := holds(t, f.unit.UnitID()); !slices.Equal(after, before) {
		t.Fatalf("holds after the drift check = %v, want %v", after, before)
	}

	next := create(t, h.Harness, f, newJob(f.unit, job.OperationRefresh, ""), nil)
	if _, err = h.Jobs.Apply(t.Context(), dispatch(&next), f.fence, nil); !errors.Is(err, job.ErrChangeHold) {
		t.Fatalf("dispatch after the drift check = %v, want ErrChangeHold", err)
	}

	assertState(t, h.Harness, next.ID, job.StateQueued)
}

// RunHeldUnit tests that a change hold stops the dispatch and the claim of a
// phase that changes resources, and lets a plan go on. Each call of newStores
// returns stores on an empty database, and a function that stores an open hold
// of another job on a unit.
func RunHeldUnit(
	t *testing.T, newStores func(t *testing.T) (RecorderHarness, func(t *testing.T, statement string)),
) {
	t.Helper()

	newHarness := func(t *testing.T) heldHarness {
		t.Helper()

		h, exec := newStores(t)

		return heldHarness{RecorderHarness: h, Exec: exec}
	}

	t.Run("a failed hold insert rolls back the changing step", func(t *testing.T) {
		t.Parallel()

		testHoldInsertRollback(t, newHarness(t))
	})

	t.Run("a signed result cannot end a restored hold", func(t *testing.T) {
		t.Parallel()

		testFinishAfterOpening(t, newHarness(t))
	})

	t.Run("the lease of another claim does not keep the hold live", func(t *testing.T) {
		t.Parallel()

		testReplacedClaim(t, newHarness(t))
	})

	t.Run("the sweep pages through holds with no operation", func(t *testing.T) {
		t.Parallel()

		testHoldScanPages(t, newHarness(t))
	})

	t.Run("a change waits in the queue", func(t *testing.T) {
		t.Parallel()

		testQueuedChangeWaits(t, newHarness(t))
	})

	t.Run("a claim that expires during a cancel holds the unit", func(t *testing.T) {
		t.Parallel()

		testExpiryDuringCancelHolds(t, newHarness(t))
	})

	testInterruptedChange(t, newHarness)
	testNextStepOnHold(t, newHarness)
	runOpeningCases(t, newHarness)

	t.Run("a plan goes on", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		f := setUp(t, h.Harness)
		h.Exec(t, openHoldOf(f.unit.UnitID()))

		j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationPlan, steps: nil})
		claimOf(t, h.Harness, runnerOne, time.Minute, runnerKind(&j))
	})

	t.Run("a claim after the hold fails the phase", func(t *testing.T) {
		t.Parallel()

		testClaimAfterHoldFails(t, newHarness(t))
	})
}

func testQueuedChangeWaits(t *testing.T, h heldHarness) {
	t.Helper()
	f := setUp(t, h.Harness)
	h.Exec(t, openHoldOf(f.unit.UnitID()))

	waiting := create(t, h.Harness, f, newJob(f.unit, job.OperationRefresh, ""), nil)

	_, err := h.Jobs.Apply(t.Context(), dispatch(&waiting), f.fence, nil)
	if !errors.Is(err, job.ErrChangeHold) || !errors.Is(err, changehold.ErrHeld) {
		t.Fatalf("dispatch on a held unit = %v, want ErrChangeHold and ErrHeld", err)
	}

	assertState(t, h.Harness, waiting.ID, job.StateQueued)
	waitsAt(t, h.Harness, f, waiting.ID, job.WaitHold{Reason: job.WaitChangeHold, For: "job-lost"})
}

// testHoldInsertRollback removes the table for the first attempt only.
// The same claim must be able to retry the step from the original version.
func testHoldInsertRollback(t *testing.T, h heldHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationRefresh, steps: changeSteps()})
	a := claim(t, h.Harness, runnerOne, longRenew, runnerKind(&j))
	mustBegin(t, h.RecorderHarness, &a, stepPrepare)
	mustEnd(t, h.RecorderHarness, &a, stepPrepare, 0)
	before := jobOf(t, h.Harness, j.ID)

	h.Exec(t, "ALTER TABLE change_holds RENAME TO unavailable_holds")
	err := h.Recorder.BeginStep(t.Context(), a.Claim, stepApply)
	h.Exec(t, "ALTER TABLE unavailable_holds RENAME TO change_holds")
	if err == nil {
		t.Fatal("a changing step began without a hold")
	}

	after := jobOf(t, h.Harness, j.ID)
	if after.Version != before.Version || after.CurrentPhaseChangeBegan() {
		t.Fatal("the failed insert changed the job or recorded the changing step")
	}

	mustBegin(t, h.RecorderHarness, &a, stepApply)
	if retried := jobOf(t, h.Harness, j.ID); !retried.CurrentPhaseChangeBegan() {
		t.Fatal("the retry did not record the changing step")
	}
}

// testFinishAfterOpening models a restore that opened the hold while
// the original lease was still live. The result belongs to the job only.
func testFinishAfterOpening(t *testing.T, h heldHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationRefresh, steps: stepsThatMayFail()})
	a := claim(t, h.Harness, runnerOne, longRenew, runnerKind(&j))
	runSteps(t, h.RecorderHarness, &a, 0)
	h.Exec(t, "UPDATE change_holds SET opened_at_ms = started_at_ms, open_code = 'restored'")
	finishPhase(t, h.RecorderHarness, &a, true, false)
	assertState(t, h.Harness, j.ID, job.StateSucceeded)

	next := create(t, h.Harness, f, newJob(f.unit, job.OperationRefresh, ""), nil)
	waitsAt(t, h.Harness, f, next.ID, job.WaitHold{Reason: job.WaitChangeHold, For: string(j.ID)})
}

// testClaimAfterHoldFails proves that no runner gets a change that was dispatched
// before the hold.
func testClaimAfterHoldFails(t *testing.T, h heldHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationRefresh, steps: changeSteps()})
	h.Exec(t, openHoldOf(f.unit.UnitID()))

	_, err := h.Claimer.Claim(t.Context(), request(runnerOne, time.Minute, runnerKind(&j)))
	if !errors.Is(err, durable.ErrNoWork) {
		t.Fatalf("Claim on a held unit = %v, want durable.ErrNoWork", err)
	}

	got := jobOf(t, h.Harness, j.ID)
	if got.State != job.StateFailed || !strings.Contains(got.Reason, "release-hold") || got.Phases[0].Claims != 0 {
		t.Fatalf("job = %s, %q, %d claims; want failed, the command of the release and no claim",
			got.State, got.Reason, got.Phases[0].Claims)
	}

	if denied := deniedClaims(t, h.Harness, &got); len(denied) != 1 {
		t.Fatalf("denied entries = %+v, want one", denied)
	}
}

// openHoldOf returns the statement that stores an open hold of another job on the
// unit unitID. The ID comes from a test and never from a request.
func openHoldOf(unitID string) string {
	return "INSERT INTO change_holds (unit_id, cause, job_id, phase, namespace_id, tool, operation_id, claim_token, " +
		"started_at_ms, opened_at_ms, open_code) VALUES ('" + unitID +
		"', 'end-not-confirmed', 'job-lost', 0, 'ns-1', 'tool', 'op-lost', 1, 1, 1, 'lease-ended')"
}

func testInterruptedChange(t *testing.T, newHarness func(*testing.T) heldHarness) {
	t.Helper()

	t.Run("interrupted change blocks the next changing step", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		f := setUp(t, h.Harness)
		j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationRefresh, steps: stepsThatMayFail()})
		a := claim(t, h.Harness, runnerOne, time.Minute, runnerKind(&j))
		runSteps(t, h.RecorderHarness, &a, noEnd)
		mustBegin(t, h.RecorderHarness, &a, stepApply)
		before := jobOf(t, h.Harness, j.ID)
		if err := h.Recorder.BeginStep(t.Context(), a.Claim, stepSettle); !errors.Is(err, job.ErrConflict) {
			t.Fatalf("second change before the first ended = %v, want conflict", err)
		}
		if after := jobOf(t, h.Harness, j.ID); after.Version != before.Version {
			t.Fatal("the refused step changed the job")
		}
		mustEnd(t, h.RecorderHarness, &a, stepApply, 0)
		mustBegin(t, h.RecorderHarness, &a, stepSettle)
	})
}

// testNextStepOnHold proves that a second changing step begins only on the hold
// that its own claim began and that still stands.
func testNextStepOnHold(t *testing.T, newHarness func(t *testing.T) heldHarness) {
	t.Helper()

	for name, tc := range map[string]struct {
		want   error
		change string
	}{
		"the hold of the claim":       {nil, "started_at_ms = 1"},
		"a hold that opened":          {job.ErrConflict, "opened_at_ms = 1, open_code = 'lease-ended'"},
		"a hold that ended":           {job.ErrConflict, "ended_at_ms = 1, end_kind = 'confirmed'"},
		"a hold of another claim":     {job.ErrConflict, "claim_token = claim_token + 1"},
		"a hold of another operation": {job.ErrConflict, "operation_id = 'op-other'"},
	} {
		t.Run("the next changing step on "+name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			f := setUp(t, h.Harness)
			j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationRefresh, steps: stepsThatMayFail()})
			a := claim(t, h.Harness, runnerOne, longRenew, runnerKind(&j))
			mustBegin(t, h.RecorderHarness, &a, "apply")
			mustEnd(t, h.RecorderHarness, &a, "apply", 0)
			h.Exec(t, "UPDATE change_holds SET "+tc.change)

			if err := h.Recorder.BeginStep(t.Context(), a.Claim, stepSettle); !errors.Is(err, tc.want) {
				t.Fatalf("BeginStep = %v, want %v", err, tc.want)
			}
		})
	}
}

// testExpiryDuringCancelHolds proves that a canceled job whose runner stopped
// after a change began keeps the unit from the next change.
func testExpiryDuringCancelHolds(t *testing.T, h heldHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	first := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationRefresh, steps: changeSteps()})
	a := claim(t, h.Harness, runnerOne, longRenew, runnerKind(&first))
	record(t, h.Harness, &a, beginApply(&a))
	shorten(t, h.Harness, &a)
	cancelJob(t, h.Harness, f, first.ID)
	expired(t, a.Claim)
	noWork(t, h.Harness, runnerTwo, runnerKind(&first), "after the claim expired during a cancel")
	assertState(t, h.Harness, first.ID, job.StateFailed)

	next := create(t, h.Harness, f, newJobWithSteps(f.unit, job.OperationRefresh, changeSteps()), nil)
	if _, err := h.Jobs.Apply(t.Context(), dispatch(&next), f.fence, nil); !errors.Is(err, job.ErrChangeHold) {
		t.Fatalf("dispatch after the canceled change = %v, want ErrChangeHold", err)
	}
}

// confirmedHolds returns the cases with no hold or with a confirmed end.
func confirmedHolds(
	write func(*testing.T, RecorderHarness, job.PhaseClaim, identity.Object, string),
) []holdCase {
	confirmed := []holdRow{{Phase: 0, OpenCode: "", EndKind: "confirmed"}}
	opened := func(code string) []holdRow { return []holdRow{{Phase: 0, OpenCode: code, EndKind: ""}} }

	return []holdCase{
		{"no changing step began", func(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
			t.Helper()
			mustBegin(t, h, a, stepPrepare)
		}, nil},
		{"the changing step runs", func(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
			t.Helper()
			runSteps(t, h, a, noEnd)
		}, []holdRow{{Phase: 0, OpenCode: "", EndKind: ""}}},
		{"success with a final state", func(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
			t.Helper()
			runSteps(t, h, a, 0)
			write(t, h, a.Claim, a.Job.Spec.Unit, "during")
			finishPhase(t, h, a, true, false)
		}, confirmed},
		{"failure with a final state", func(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
			t.Helper()
			runSteps(t, h, a, 1)
			write(t, h, a.Claim, a.Job.Spec.Unit, "during")
			finishPhase(t, h, a, false, false)
		}, confirmed},
		{"success without a final state", func(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
			t.Helper()
			runSteps(t, h, a, 0)
			finishPhase(t, h, a, true, false)
		}, opened("final-state-missing")},
		{"failure without a final state", func(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
			t.Helper()
			runSteps(t, h, a, 1)
			finishPhase(t, h, a, false, false)
		}, opened("final-state-missing")},
		{
			"success with only an intermediate state",
			func(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
				t.Helper()
				runSteps(t, h, a, 0)
				write(t, h, a.Claim, a.Job.Spec.Unit, "partial")
				finishPhase(t, h, a, true, false)
			},
			opened("final-state-missing"),
		},
		{"success after a refused final state", func(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
			t.Helper()
			runSteps(t, h, a, 0)
			write(t, h, a.Claim, a.Job.Spec.Unit, "refused")
			finishPhase(t, h, a, true, false)
		}, opened("final-state-refused")},
	}
}

// openHolds returns the cases that leave the hold open.
func openHolds() []holdCase {
	opened := func(code string) []holdRow { return []holdRow{{Phase: 0, OpenCode: code, EndKind: ""}} }

	return []holdCase{
		{
			"success after the launcher lost its lease",
			func(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
				t.Helper()
				runSteps(t, h, a, 0)
				finishPhase(t, h, a, true, true)
			},
			opened("lease-lost-reported"),
		},
		{
			"failure after the launcher lost its lease",
			func(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
				t.Helper()
				runSteps(t, h, a, 1)
				finishPhase(t, h, a, false, true)
			},
			opened("lease-lost-reported"),
		},
		{"failure after a signal", func(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
			t.Helper()
			runSteps(t, h, a, killedExit)
			finishPhase(t, h, a, false, false)
		}, opened("step-not-ended")},
		{"failure with no exit code", func(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
			t.Helper()
			runSteps(t, h, a, -1)
			finishPhase(t, h, a, false, false)
		}, opened("step-not-ended")},
		{"failure with no end of the step", func(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
			t.Helper()
			runSteps(t, h, a, noEnd)
			finishPhase(t, h, a, false, false)
		}, opened("step-not-ended")},
		{"the runner gives the phase back", func(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
			t.Helper()
			runSteps(t, h, a, 0)

			if err := h.Claimer.Release(t.Context(), a.Claim, job.ReleaseGiveBack); err != nil {
				t.Fatalf("Release = %v", err)
			}
		}, opened("given-back")},
		{"the lease ends", endByTakeover, opened("lease-ended")},
		{"the server ends the job", func(t *testing.T, h RecorderHarness, f fixture, a *job.Assignment) {
			t.Helper()
			runSteps(t, h, a, 0)

			j := jobOf(t, h.Harness, a.Claim.Job)
			apply(t, h.Harness, f, change(&j, job.EventPhaseFailed))
		}, opened("reconciled")},
		{"the server ends a canceling job", func(t *testing.T, h RecorderHarness, f fixture, a *job.Assignment) {
			t.Helper()
			runSteps(t, h, a, 0)

			j := cancelJob(t, h.Harness, f, a.Claim.Job)
			apply(t, h.Harness, f, change(&j, job.EventPhaseFailed))
		}, opened("canceled")},
	}
}

// openSuccesses returns the cases in which the phase succeeds, and leaves the hold
// open because a changing step that may fail did not end by itself.
func openSuccesses() []holdCase {
	exits := map[string]int{"after a signal": killedExit, "with no exit code": -1}
	cases := make([]holdCase, 0, len(exits))

	for name, exit := range exits {
		cases = append(cases, holdCase{
			"success " + name, func(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
				t.Helper()
				runSteps(t, h, a, exit)
				finishPhase(t, h, a, true, false)

				if j := jobOf(t, h.Harness, a.Claim.Job); j.State != job.StateSucceeded {
					t.Errorf("job = %s, want %s", j.State, job.StateSucceeded)
				}
			},
			[]holdRow{{Phase: 0, OpenCode: "step-not-ended", EndKind: ""}},
		})
	}

	return cases
}

// stepSettle is a second step that can change resources.
const stepSettle = "settle"

// stepsThatMayFail returns the steps of changeSteps, whose changing step may
// fail, and one more changing step after them.
func stepsThatMayFail() []job.Step {
	steps := changeSteps()
	last := &steps[len(steps)-1]
	last.AllowFailure = true

	settle := *last
	settle.Name = stepSettle

	return append(steps, settle)
}

const (
	// killedExit is the exit code of a step that SIGKILL ended.
	killedExit = 137
	// noEnd makes runSteps leave the changing step with no end.
	noEnd = -2
)

// runSteps begins the steps of a, and ends the step apply with exit. With noEnd
// that step goes on, and no later step begins.
func runSteps(t *testing.T, h RecorderHarness, a *job.Assignment, exit int) {
	t.Helper()

	mustBegin(t, h, a, stepPrepare)
	mustEnd(t, h, a, stepPrepare, 0)
	mustBegin(t, h, a, "apply")

	if exit == noEnd {
		return
	}

	mustEnd(t, h, a, "apply", exit)
	mustBegin(t, h, a, stepSettle)
	mustEnd(t, h, a, stepSettle, 0)
}

// finishPhase reports the result of the phase of a.
func finishPhase(t *testing.T, h RecorderHarness, a *job.Assignment, succeeded, leaseLost bool) {
	t.Helper()

	result := job.Outcome{
		Succeeded:     succeeded,
		LeaseLost:     leaseLost,
		Message:       "",
		ResourcesLeft: nil,
		UnstoredState: nil,
	}
	if err := h.Claimer.Finish(t.Context(), a.Claim, result); err != nil {
		t.Fatalf("Finish = %v", err)
	}
}

// endByTakeover lets the lease of a end, and another runner asks for work.
func endByTakeover(t *testing.T, h RecorderHarness, _ fixture, a *job.Assignment) {
	t.Helper()

	runSteps(t, h, a, 0)
	lapse(t, h.Harness, a)

	j := jobOf(t, h.Harness, a.Claim.Job)

	_, err := h.Claimer.Claim(t.Context(), request(runnerTwo, time.Minute, runnerKind(&j)))
	if !errors.Is(err, durable.ErrNoWork) {
		t.Fatalf("takeover = %v, want durable.ErrNoWork", err)
	}
}

// RunHoldState checks the reason and the ended hold after a signed finish.
// write stores a version under the claim of the job on the given unit. For a
// partial write it stops at a pending declaration or a journal batch. For a
// journal write it stores the built checkpoint too.
func RunHoldState(
	t *testing.T, newHarness func(t *testing.T) (RecorderHarness, func(*testing.T, string) []string),
	write func(*testing.T, RecorderHarness, job.PhaseClaim, identity.Object, string),
) {
	t.Helper()

	for _, tool := range []string{"opentofu", holdStackTool} {
		cases := []string{"no write", holdBefore, holdDuring, "failed", "partial", "refused"}
		if tool == holdStackTool {
			cases = append(cases, holdJournal)
		}

		for _, when := range cases {
			t.Run(tool+"/"+when, func(t *testing.T) {
				t.Parallel()

				h, holds := newHarness(t)
				f := setUp(t, h.Harness)
				if tool == holdStackTool {
					unit, err := h.Domain.CreateUnit(t.Context(), f.fence, tool, "web/prod")
					if err != nil {
						t.Fatal(err)
					}

					f.unit = unit
				}

				testHoldReason(t, h, f, holds, holdWrite{when: when, write: write})
			})
		}
	}
}

const (
	holdStackTool = "pulumi"
	holdDuring    = "during"
	holdBefore    = "before"
	holdJournal   = "journal"
)

// holdWrite is the state write of a test of a signed finish.
type holdWrite struct {
	when  string
	write func(*testing.T, RecorderHarness, job.PhaseClaim, identity.Object, string)
}

// testHoldReason runs one changing phase and checks the stored result.
func testHoldReason(t *testing.T, h RecorderHarness, f fixture, holds func(*testing.T, string) []string, w holdWrite) {
	t.Helper()

	j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationRefresh, steps: stepsThatMayFail()})
	a := claimOf(t, h.Harness, runnerOne, time.Minute, runnerKind(&j))
	if w.when == holdBefore {
		w.write(t, h, a.Claim, f.unit, w.when)
	}

	runSteps(t, h, a, noEnd)
	exit, message := holdWriteResult(t, h, a.Claim, f.unit, w)

	mustEnd(t, h, a, "apply", exit)
	mustBegin(t, h, a, stepSettle)
	mustEnd(t, h, a, stepSettle, 0)
	result := job.Outcome{
		Succeeded:     exit == 0,
		LeaseLost:     false,
		Message:       message,
		ResourcesLeft: nil,
		UnstoredState: nil,
	}
	if err := h.Claimer.Finish(t.Context(), a.Claim, result); err != nil {
		t.Fatal(err)
	}

	wantHold := holdWant(w.when)
	j = jobOf(t, h.Harness, j.ID)
	if got := holds(t, j.Spec.Unit.UnitID()); !slices.Equal(got, []string{wantHold}) {
		t.Errorf("holds = %v, want %s", got, wantHold)
	}
	checkHoldReason(t, &j, message, w.when)
}

func holdWriteResult(
	t *testing.T, h RecorderHarness, claim job.PhaseClaim, unit identity.Object, w holdWrite,
) (int, string) {
	t.Helper()
	switch w.when {
	case "no write", holdBefore:
		// This phase makes no write after the changing step begins.
		return 0, ""
	case "failed":
		return 1, "apply failed"
	default:
		w.write(t, h, claim, unit, w.when)

		return 0, ""
	}
}

func holdWant(when string) string {
	switch when {
	case holdDuring, holdJournal:
		return "0//confirmed"
	case "refused":
		return "0/final-state-refused/"
	default:
		return "0/final-state-missing/"
	}
}

func checkHoldReason(t *testing.T, j *job.Job, message, when string) {
	t.Helper()
	stored := when == holdDuring || when == holdJournal
	missing := strings.Contains(j.Reason, missingStateReason)
	if !j.State.Terminal() || missing == stored || !strings.Contains(j.Reason, message) {
		t.Errorf("job = %s, reason = %q, write = %s", j.State, j.Reason, when)
	}
}
