package jobtest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/manuallock"
)

func testApplyConflict(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	stored := create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)
	stale := change(&stored, job.EventCancel)
	stale.Version = stored.Version - 1

	if _, err := h.Jobs.Apply(t.Context(), stale, f.fence, nil); !errors.Is(err, job.ErrConflict) {
		t.Fatalf("Apply on an older version = %v, want ErrConflict", err)
	}

	assertState(t, h, stored.ID, job.StateQueued)
}

func testApplyTransition(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	stored := create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)

	_, err := h.Jobs.Apply(t.Context(), change(&stored, job.EventStateObserved), f.fence, nil)
	if !errors.Is(err, job.ErrTransition) {
		t.Fatalf("Apply(state-observed) on queued = %v, want ErrTransition", err)
	}

	assertState(t, h, stored.ID, job.StateQueued)
}

// runApplyPhase creates a refresh job, whose only phase changes state, and
// dispatches it, so that it holds its unit.
func runApplyPhase(t *testing.T, h Harness, f fixture) job.Job {
	t.Helper()

	j := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)

	return apply(t, h, f, dispatch(&j))
}

func testUnitBusy(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	first := runApplyPhase(t, h, f)
	second := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)

	if _, err := h.Jobs.Apply(t.Context(), dispatch(&second), f.fence, nil); !errors.Is(err, job.ErrUnitBusy) {
		t.Fatalf("second change dispatch while %s holds the unit = %v, want ErrUnitBusy", first.ID, err)
	}

	assertState(t, h, second.ID, job.StateQueued)
}

// checkRefusedDispatchKeepsAudit dispatches j with an audit entry, expects the
// refusal want, and checks that the refused change left no audit entry.
func checkRefusedDispatchKeepsAudit(t *testing.T, h Harness, f fixture, j *job.Job, want error) {
	t.Helper()

	before, err := h.Domain.AuditEntries(t.Context(), f.fence.Namespace)
	if err != nil {
		t.Fatalf("AuditEntries = %v", err)
	}

	_, err = h.Jobs.Apply(t.Context(), dispatch(j), f.fence,
		[]audit.Entry{entry(f.unit, job.ActionUnitRunApply)})
	if !errors.Is(err, want) {
		t.Fatalf("Apply = %v, want %v", err, want)
	}

	after, err := h.Domain.AuditEntries(t.Context(), f.fence.Namespace)
	if err != nil || len(after) != len(before) {
		t.Fatalf("audit entries after a refused change = %d, %v; want %d", len(after), err, len(before))
	}
}

func testAuditRollback(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	runApplyPhase(t, h, f)
	second := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)

	checkRefusedDispatchKeepsAudit(t, h, f, &second, job.ErrUnitBusy)
}

func testUnitFrees(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	first := runApplyPhase(t, h, f)
	claimOp(t, h, "runner-1", job.RunnerKind(first.Spec.Pool), time.Minute)
	first = claimed(t, h, f, &first, "runner-1")

	if got := apply(t, h, f, change(&first, job.EventLastPhaseDone)); got.State != job.StateSucceeded {
		t.Fatalf("last phase done = %s, want succeeded", got.State)
	}

	second := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)
	if got := apply(t, h, f, dispatch(&second)); got.State != job.StateDispatched {
		t.Fatalf("dispatch after the phase ended = %s, want dispatched", got.State)
	}
}

func testPlanDoesNotHold(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	runApplyPhase(t, h, f)

	plan := create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)
	if got := apply(t, h, f, dispatch(&plan)); got.State != job.StateDispatched {
		t.Fatalf("plan dispatch = %s, want dispatched", got.State)
	}
}

func testFrozen(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	freeze(t, h, f)

	plain := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)
	if _, err := h.Jobs.Apply(t.Context(), dispatch(&plain), f.fence, nil); !errors.Is(err, job.ErrFrozen) {
		t.Fatalf("change dispatch in a freeze = %v, want ErrFrozen", err)
	}

	assertState(t, h, plain.ID, job.StateQueued)
}

// breakGlassReason is the reason of each break-glass of the dispatch cases.
const breakGlassReason = "outage"

func testBreakGlass(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	fr := freeze(t, h, f)

	withGlass := newJob(f.unit, job.OperationRefresh, "")
	withGlass.BreakGlass = &job.BreakGlass{Reason: breakGlassReason, Freeze: fr.ID}
	glass := create(t, h, f, withGlass, nil)

	if got := apply(t, h, f, dispatch(&glass)); got.State != job.StateDispatched {
		t.Fatalf("break-glass dispatch = %s, want dispatched", got.State)
	}
}

// testBreakGlassNamesActiveFreeze proves that the store compares the freeze
// that a break-glass names with the freeze that is active in the transaction.
// A break-glass that names an ended freeze, a freeze that does not exist or no
// freeze gives ErrFrozen. A break-glass that names the active freeze passes.
func testBreakGlassNamesActiveFreeze(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	ended := freeze(t, h, f)

	err := h.Freezes.EndFreeze(t.Context(), ended.ID, "bo", f.fence, entry(f.unit, job.ActionNamespaceManageFreezes))
	if err != nil {
		t.Fatalf("EndFreeze = %v", err)
	}

	active := freeze(t, h, f)

	for _, name := range []string{ended.ID, "frz-unknown", ""} {
		spec := newJob(f.unit, job.OperationRefresh, "")
		spec.BreakGlass = &job.BreakGlass{Reason: breakGlassReason, Freeze: name}
		stale := create(t, h, f, spec, nil)

		if _, err := h.Jobs.Apply(t.Context(), dispatch(&stale), f.fence, nil); !errors.Is(err, job.ErrFrozen) {
			t.Fatalf("dispatch with a break-glass that names %q = %v, want ErrFrozen", name, err)
		}

		assertState(t, h, stale.ID, job.StateQueued)

		// The unit is free again for the next job.
		if got := apply(t, h, f, change(&stale, job.EventCancel)); got.State != job.StateCanceled {
			t.Fatalf("cancel = %s, want canceled", got.State)
		}
	}

	spec := newJob(f.unit, job.OperationRefresh, "")
	spec.BreakGlass = &job.BreakGlass{Reason: breakGlassReason, Freeze: active.ID}
	glass := create(t, h, f, spec, nil)

	if got := apply(t, h, f, dispatch(&glass)); got.State != job.StateDispatched {
		t.Fatalf("dispatch with a break-glass that names the active freeze = %s, want dispatched", got.State)
	}
}

func testFreezeEnds(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	fr := freeze(t, h, f)
	j := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)

	if _, err := h.Jobs.Apply(t.Context(), dispatch(&j), f.fence, nil); !errors.Is(err, job.ErrFrozen) {
		t.Fatalf("change dispatch in a freeze = %v, want ErrFrozen", err)
	}

	err := h.Freezes.EndFreeze(t.Context(), fr.ID, "bo", f.fence, entry(f.unit, job.ActionNamespaceManageFreezes))
	if err != nil {
		t.Fatalf("EndFreeze = %v", err)
	}

	if got := apply(t, h, f, dispatch(&j)); got.State != job.StateDispatched {
		t.Fatalf("dispatch after the freeze = %s, want dispatched", got.State)
	}
}

// testCancelFrozen proves that a cancel succeeds during a freeze: the freeze
// refuses only a start and a phase dispatch.
func testCancelFrozen(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	plain := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)
	freeze(t, h, f)

	if got := apply(t, h, f, change(&plain, job.EventCancel)); got.State != job.StateCanceled {
		t.Fatalf("cancel in a freeze = %s, want canceled", got.State)
	}
}

func cancelCases() []suiteCase {
	return []suiteCase{
		{"a cancel before dispatch leaves no runner operation", testCancelQueued},
		{"a cancel of a dispatched job cancels its operation", testCancelDispatched},
		{"a cancel of a running job requests the cancel of its operation", testCancelRunning},
		{"a cancel of a job queued after its plan phase keeps the ended operation", testCancelQueuedAfterPlan},
		{"a cancel in awaiting-approval ends the job and keeps the ended operation", testCancelAwaitingApproval},
		{"a cancel between the two parts of a claim ends the job, then the operation", testCancelBetweenClaims},
		{"a write-back that ends with no delivery abandons", testEndWithoutDelivery},
	}
}

// A queued job has no operation until dispatch. Cancel must not start one.
func testCancelQueued(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)
	assertState(t, h, j.ID, job.StateQueued)
	cancelJob(t, h, f, j.ID)
	got := jobOf(t, h, j.ID)
	if got.State != job.StateCanceled || len(got.Phases) != 1 || got.Phases[0].Operation != "" {
		t.Fatal("want a canceled plan job with no phase operation")
	}

	ops, err := h.Durable.List(t.Context(), durable.Filter{Kind: runnerKind(&j), States: nil, Limit: 1})
	if err != nil || len(ops) != 0 {
		t.Fatalf("runner operations after cancel = %d, %v, want none", len(ops), err)
	}
}

func testCancelDispatched(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := runApplyPhase(t, h, f)

	got := apply(t, h, f, change(&j, job.EventCancel))
	if got.State != job.StateCanceled {
		t.Fatalf("cancel of a dispatched job = %s, want canceled", got.State)
	}

	op, err := h.Durable.Get(t.Context(), durable.ID(got.Phases[0].Operation))
	if err != nil || op.State != durable.StateCanceled {
		t.Fatalf("operation = %s, %v; want canceled", op.State, err)
	}
}

func testCancelRunning(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := runApplyPhase(t, h, f)
	claimOp(t, h, "runner-1", job.RunnerKind(j.Spec.Pool), time.Minute)

	j = claimed(t, h, f, &j, "runner-1")
	got := apply(t, h, f, change(&j, job.EventCancel))

	if got.State != job.StateCanceling {
		t.Fatalf("cancel of a running job = %s, want canceling", got.State)
	}

	op, err := h.Durable.Get(t.Context(), durable.ID(got.Phases[0].Operation))
	if err != nil || op.State != durable.StateRunning || !op.CancelRequested {
		t.Fatalf("operation = %s, cancel %v, %v; want running with a cancel request", op.State,
			op.CancelRequested, err)
	}
}

func testTakeover(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := runApplyPhase(t, h, f)
	operation := j.Phases[0].Operation

	first := claimOp(t, h, "runner-1", job.RunnerKind(j.Spec.Pool), longRenew)
	j = claimed(t, h, f, &j, "runner-1")

	shortenOp(t, h, first.Claim)

	op := claimAfterExpiry(t, h, "runner-2", job.RunnerKind(j.Spec.Pool))
	if string(op.ID) != operation || op.Claim.Token != first.Claim.Token+1 {
		t.Fatalf("takeover claim = %s, token %d; want %s with the token after %d", op.ID, op.Claim.Token, operation,
			first.Claim.Token)
	}

	got := claimed(t, h, f, &j, "runner-2")
	if got.State != job.StateRunning || got.Phases[0].Operation != operation || got.Phases[0].Claims != 2 ||
		got.Phases[0].Executor != "runner-2" {
		t.Fatalf("takeover = %s, operation %s, claims %d, executor %s; want running on %s, 2 claims, runner-2",
			got.State, got.Phases[0].Operation, got.Phases[0].Claims, got.Phases[0].Executor, operation)
	}
}

// shortLease expires inside one case. expiryWait is the longest wait for
// it, on the clock of the store, and pollEvery the interval of the wait.
const (
	shortLease = 300 * time.Millisecond
	expiryWait = 10 * time.Second
	pollEvery  = 25 * time.Millisecond
)

// claimAfterExpiry claims an operation of kind k for owner as soon as the
// claim before it expires on the clock of the store.
func claimAfterExpiry(t *testing.T, h Harness, owner string, k durable.Kind) durable.Operation {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), expiryWait)
	defer cancel()

	tick := time.NewTicker(pollEvery)
	defer tick.Stop()

	for {
		op, err := h.Durable.Claim(ctx, durable.ClaimRequest{
			Owner: owner, Kinds: []durable.Kind{k}, MaxVersions: nil, Lease: time.Minute,
			TakeCanceled: false,
		})
		if err == nil {
			return op
		}

		if !errors.Is(err, durable.ErrNoWork) {
			t.Fatalf("durable Claim = %v", err)
		}

		select {
		case <-ctx.Done():
			t.Fatalf("no takeover within %v", expiryWait)
		case <-tick.C:
		}
	}
}

// orphanPage is the page size of the orphan reads of the restore case.
const orphanPage = 10

func testFailDuringCancel(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := runApplyPhase(t, h, f)
	claimOp(t, h, "runner-1", job.RunnerKind(j.Spec.Pool), time.Minute)

	j = claimed(t, h, f, &j, "runner-1")
	j = apply(t, h, f, change(&j, job.EventCancel))

	failed := change(&j, job.EventPhaseFailed)
	failed.Reason = "the executor stopped during step \"apply\": read the state of the unit"

	got := apply(t, h, f, failed)
	if got.State != job.StateFailed || got.Reason != failed.Reason {
		t.Fatalf("failure during a cancel = %s, %q; want failed with the reason", got.State, got.Reason)
	}
}

func testOrphans(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	live := runApplyPhase(t, h, f)
	queued := create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)

	other, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", "dns")
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}

	lost := newJob(other, job.OperationRefresh, "")
	lost = new(create(t, h, f, lost, dispatchOf(lost)))

	// A restore of the control tables keeps the operations as they were.
	// Here the operation of lost ends with no change of its job.
	if err = h.Durable.Cancel(t.Context(), durable.ID(lost.Phases[0].Operation)); err != nil {
		t.Fatalf("durable Cancel = %v", err)
	}

	orphans, damaged, err := h.Jobs.Orphans(t.Context(), orphanPage)
	if err != nil || len(orphans) != 1 || orphans[0].Job.ID != lost.ID || orphans[0].Missing || len(damaged) != 0 {
		t.Fatalf("Orphans = %v, %v; want only %s with an ended operation (not %s or %s)", orphanIDs(orphans), err,
			lost.ID, live.ID, queued.ID)
	}

	if got := reconcile(t, h, f, &orphans[0]); got.State != job.StateFailed {
		t.Fatalf("reconcile of an orphan = %s, want failed", got.State)
	}

	if orphans, damaged, err = h.Jobs.Orphans(t.Context(), orphanPage); err != nil || len(orphans) != 0 ||
		len(damaged) != 0 {
		t.Fatalf("Orphans after the reconcile = %v, %v; want none", orphanIDs(orphans), err)
	}
}

// reconcile applies the event of AfterOperationEnded to the orphan o, as
// the reconcile schedule does, and returns the job.
func reconcile(t *testing.T, h Harness, f fixture, o *job.Orphan) job.Job {
	t.Helper()

	ev, reason, err := job.AfterOperationEnded(o)
	if err != nil {
		t.Fatalf("AfterOperationEnded = %v", err)
	}

	c := change(&o.Job, ev)
	c.Reason = reason

	return apply(t, h, f, c)
}

// orphanIDs returns the job IDs of orphans, in order.
func orphanIDs(orphans []job.Orphan) []job.ID {
	out := make([]job.ID, 0, len(orphans))
	for i := range orphans {
		out = append(out, orphans[i].Job.ID)
	}

	return out
}

// The holder and the reason of the manual lock that the cases put on a unit.
const (
	lockHolder = "alice"
	lockReason = "change window closed"
)

// lockUnit puts a manual lock of lockHolder on the unit of f.
func lockUnit(t *testing.T, h Harness, f fixture) {
	t.Helper()

	target := manuallock.UnitTarget(collection.UnitRef{
		Namespace: f.unit.Namespace(), Tool: f.unit.Tool(), Name: f.unit.UnitName(),
	})

	if err := h.Domain.PutManualLock(t.Context(), f.fence, target, lockHolder, lockReason); err != nil {
		t.Fatalf("PutManualLock = %v", err)
	}
}

// unlockUnit removes the manual lock of the unit of f.
func unlockUnit(t *testing.T, h Harness, f fixture) {
	t.Helper()

	target := manuallock.UnitTarget(collection.UnitRef{
		Namespace: f.unit.Namespace(), Tool: f.unit.Tool(), Name: f.unit.UnitName(),
	})

	if err := h.Domain.RemoveManualLock(t.Context(), f.fence, target); err != nil {
		t.Fatalf("RemoveManualLock = %v", err)
	}
}

func testLocked(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	other, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", "dns")
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}

	lockUnit(t, h, f)

	// Every phase kind is refused, a plan phase too: a manual lock stops the
	// jobs of the unit, not only its changes.
	for _, op := range []job.Operation{job.OperationPlan, job.OperationRefresh} {
		j := create(t, h, f, newJob(f.unit, op, ""), nil)

		_, err := h.Jobs.Apply(t.Context(), dispatch(&j), f.fence, nil)
		if !errors.Is(err, job.ErrLocked) {
			t.Fatalf("dispatch of %s on a locked unit = %v, want ErrLocked", op, err)
		}

		// fmt.Sprint, not err.Error(): nilaway cannot see that errors.Is is false for nil.
		if text := fmt.Sprint(err); !strings.Contains(text, lockHolder) || !strings.Contains(text, lockReason) {
			t.Errorf("error = %q, want the holder and the reason", text)
		}

		assertState(t, h, j.ID, job.StateQueued)
	}

	// A lock on one unit stops no other unit.
	j := create(t, h, f, newJob(other, job.OperationRefresh, ""), nil)
	if got := apply(t, h, f, dispatch(&j)); got.State != job.StateDispatched {
		t.Fatalf("dispatch on another unit = %s, want dispatched", got.State)
	}
}

func testNamespaceLocked(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	other, err := h.Domain.CreateUnit(t.Context(), f.fence, "pulumi", "web/prod")
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}

	elsewhere, err := h.Domain.CreateNamespace(t.Context(), "globex")
	if err != nil {
		t.Fatalf("CreateNamespace = %v", err)
	}

	foreign, err := h.Domain.CreateUnit(t.Context(), elsewhere, "opentofu", "network")
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}

	target := manuallock.NamespaceTarget(f.fence.Namespace)
	if err := h.Domain.PutManualLock(t.Context(), f.fence, target, lockHolder, lockReason); err != nil {
		t.Fatalf("PutManualLock = %v", err)
	}

	units := []identity.Object{f.unit, other}
	for i := range units {
		j := create(t, h, f, newJob(units[i], job.OperationRefresh, ""), nil)
		if _, err := h.Jobs.Apply(t.Context(), dispatch(&j), f.fence, nil); !errors.Is(err, job.ErrLocked) {
			t.Fatalf("dispatch on %s in a locked namespace = %v, want ErrLocked", units[i], err)
		}
	}

	away := fixture{fence: elsewhere, unit: foreign}

	j := create(t, h, away, newJob(foreign, job.OperationRefresh, ""), nil)
	if got := apply(t, h, away, dispatch(&j)); got.State != job.StateDispatched {
		t.Fatalf("dispatch in another namespace = %s, want dispatched", got.State)
	}
}

func testBreakGlassNotPastLock(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	fr := freeze(t, h, f)
	lockUnit(t, h, f)

	withGlass := newJob(f.unit, job.OperationRefresh, "")
	withGlass.BreakGlass = &job.BreakGlass{Reason: breakGlassReason, Freeze: fr.ID}
	glass := create(t, h, f, withGlass, nil)

	// The break-glass passes the freeze (testBreakGlass) and not the lock.
	if _, err := h.Jobs.Apply(t.Context(), dispatch(&glass), f.fence, nil); !errors.Is(err, job.ErrLocked) {
		t.Fatalf("break-glass dispatch on a locked unit = %v, want ErrLocked", err)
	}

	assertState(t, h, glass.ID, job.StateQueued)
}

func testLockedQueue(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	lockUnit(t, h, f)

	j := newJob(f.unit, job.OperationRefresh, "")
	j.Wait = job.WaitLocked
	queued := create(t, h, f, j, nil)

	// The queue timeout still ends a locked job.
	expired := apply(t, h, f, change(&queued, job.EventExpire))
	if expired.State != job.StateExpired {
		t.Fatalf("expire of a locked job = %s, want expired", expired.State)
	}

	waiting := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)
	if _, err := h.Jobs.Apply(t.Context(), dispatch(&waiting), f.fence, nil); !errors.Is(err, job.ErrLocked) {
		t.Fatalf("dispatch on a locked unit = %v, want ErrLocked", err)
	}

	unlockUnit(t, h, f)

	if got := apply(t, h, f, dispatch(&waiting)); got.State != job.StateDispatched {
		t.Fatalf("dispatch after the unlock = %s, want dispatched", got.State)
	}
}

func testLockRunsOn(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	running := runApplyPhase(t, h, f)
	claimOp(t, h, "runner-1", job.RunnerKind(running.Spec.Pool), time.Minute)
	running = claimed(t, h, f, &running, "runner-1")

	lockUnit(t, h, f)

	// The phase runs to its end: no event after the dispatch meets the lock.
	if got := apply(t, h, f, change(&running, job.EventLastPhaseDone)); got.State != job.StateSucceeded {
		t.Fatalf("last phase done under a manual lock = %s, want succeeded", got.State)
	}
}

func testLockedAuditRollback(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	lockUnit(t, h, f)

	j := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)

	checkRefusedDispatchKeepsAudit(t, h, f, &j, job.ErrLocked)
}
