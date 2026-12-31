package jobtest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// The pause that lets the clock of a store pass a millisecond, and the number
// of jobs that the expiry case makes.
const (
	clockStep    = 2 * time.Millisecond
	expiryJobs   = 3
	smallestStep = time.Millisecond
)

// reconcileCases returns the cases of the reconcile and of the time of the last
// state change that it reads.
func reconcileCases() []suiteCase {
	return []suiteCase{
		{"recheck adds an approval default once at the queued version", testRequireDefaults},
		{"recheck refuses a stale fence", testDefaultFence},
		{"recheck refuses a queued phase with a claim", testDefaultClaim},
		{"recheck rolls back the wait if the audit fails", testDefaultAuditFailure},
		{"recheck blocks a failed read and keeps a removed default", testQueuedDefaults},
		{"a dispatch clears the reason of the replan before it", testDispatchClearsReason},
		{"a job keeps the time of its last state change, and List filters by it", testStateChangedAt},
		{"the reconcile leaves a locked job queued and dispatches it after the unlock", testReconcileLocked},
		{"the reconcile dispatches a queued job when the unit is free again", testReconcileUnitBusy},
		{"the reconcile shows the freeze that a queued job waits for", testReconcileFrozen},
		{"a freeze denial survives a failed wait write", testFreezeWaitConflict},
		{"a freeze denial survives a missing wait grant", testFreezeWaitDenied},
		{"a job that plans again records the freeze again", testReconcileFrozenAfterReplan},
		{"the reconcile shows a new holder of a queued job one time", testReconcileNewHolder},
		{"a hold refuses a wait that is not valid", testHoldHostile},
		{"the reconcile moves a queued job with a closed gate to awaiting-approval", testReconcileGate},
		{"the reconcile dispatches a queued job whose gate has its approval", testReconcileApprovedGate},
		{"the reconcile dispatches after the approver left the group", testReconcileApproverLeftGroup},
		{"the reconcile opens a waiting job whose step meets the shorter window", testReconcileWindowStillMet},
		{"the reconcile opens a waiting job when the setting goes off", testReconcileWindowSettingOff},
		{"the approval of a machine stops counting when its default gets a window", testReconcileWindowMachine},
		{"the reconcile dispatches a job with a none confirmation, with the setting off", testReconcileConfirmationOff},
		{"the reconcile keeps a job whose confirmation records none, with the setting on", testReconcileConfirmationOn},
		{
			"the reconcile keeps a job with two gates and two people waiting",
			func(t *testing.T, h Harness) {
				t.Helper()
				testReconcileSeveralGates(t, h, "cy", "di")
			},
		},
		{
			"the reconcile dispatches a job with two gates after the third person",
			func(t *testing.T, h Harness) {
				t.Helper()
				testReconcileSeveralGates(t, h, "cy", "di", "ed")
			},
		},
		{"the reconcile fails a queued job whose plan phase stored no plan, and never replans it", testReconcileNoPlan},
		{"the reconcile fails a queued job whose unit is gone", testReconcileUnitGone},
		{"the reconcile expires the jobs past their queue, dispatch and state timeouts", testReconcileExpires},
		{"the reconcile reads the review request of a job before it expires", testReconcileReviewed},
		{"a slow Git host holds back the reconcile for one read", testReconcileSlowReviews},
		{"the store refuses a merge at a time that cannot be", testMergeTime},
		{"the reconcile reads no review request without its permission", testReconcileReviewDenied},
		{"the reconcile expires nothing before a timeout", testReconcileNotYet},
		{"the reconcile ends the orphans and no other job", testReconcileOrphans},
		{"a second run of the reconcile changes nothing", testReconcileTwice},
		{"two reconcilers at the same time dispatch each queued job once", testReconcileConcurrent},
		{"a failed read of the orphans does not stop the expiry and the dispatch", testReconcileOrphanReadFails},
	}
}

// reconciler returns the reconciler over the stores of h, with a clock that is
// ahead of the real time by ahead.
func reconciler(t *testing.T, h Harness, ahead time.Duration) *job.Reconciler {
	t.Helper()

	return reconcilerOver(t, h, h.Jobs, ahead)
}

// reconcilerOver returns the reconciler over the job store jobs and the
// namespaces of h, with a clock that is ahead of the real time by ahead.
func reconcilerOver(t *testing.T, h Harness, jobs job.Store, ahead time.Duration) *job.Reconciler {
	t.Helper()

	return reconcilerWithGuard(t, h, jobs, ahead, freshstep.Guard{})
}

// reconcilerWithGuard is reconcilerOver with the fresh guard g of the gates.
func reconcilerWithGuard(
	t *testing.T, h Harness, jobs job.Store, ahead time.Duration, g freshstep.Guard,
) *job.Reconciler {
	t.Helper()

	r, err := job.NewReconciler(reconcilerConfigOf(t, h, jobs, ahead, g))
	if err != nil {
		t.Fatalf("NewReconciler = %v", err)
	}

	return r
}

// reconcilerConfig sets up the job store with no approval defaults and gates that allow each plan.
func reconcilerConfig(t *testing.T, h Harness, jobs job.Store) job.ReconcilerConfig {
	t.Helper()

	return reconcilerConfigOf(t, h, jobs, 0, freshstep.Guard{})
}

// reconcilerConfigOf is the configuration of reconcilerWithGuard.
func reconcilerConfigOf(
	t *testing.T, h Harness, jobs job.Store, ahead time.Duration, g freshstep.Guard,
) job.ReconcilerConfig {
	t.Helper()

	return job.ReconcilerConfig{
		Reviews: nil,
		Recheck: func(context.Context, *job.Job) (job.Decision, error) {
			return job.Decision{Allow: true, Reason: "", PolicyVersion: "", Gates: nil}, nil
		},
		DecidePlan:      gatesWith(gate.ResultAllow),
		Store:           jobs,
		Principal:       HousekeepingPrincipal(t, "job-reconcile"),
		Authorizer:      AllowAll{},
		Namespaces:      h.Namespaces,
		QueueTimeout:    0,
		DispatchTimeout: 0,
		StateTimeout:    0,
		MaxPlanAge:      0,
		Approvers:       gate.ApproverPolicy{Production: false, IsDev: nil},
		FreshGuard:      g,
		Batch:           0,
		Now:             func() time.Time { return time.Now().Add(ahead) },
		Log:             nil,
	}
}

// runReconcile runs one reconcile of h and fails t on an error.
func runReconcile(t *testing.T, h Harness, ahead time.Duration) job.ReconcileResult {
	t.Helper()

	res, err := reconciler(t, h, ahead).Reconcile(t.Context())
	if err != nil {
		t.Fatalf("Reconcile = %v", err)
	}

	return res
}

// reconcileEntries returns the audit entries that the reconcile wrote for the
// job id.
func reconcileEntries(t *testing.T, h Harness, f fixture, id job.ID) int {
	t.Helper()

	entries, err := h.Domain.AuditEntries(t.Context(), f.fence.Namespace)
	if err != nil {
		t.Fatalf("AuditEntries = %v", err)
	}

	n := 0

	for i := range entries {
		e := &entries[i]
		if e.Subject == "housekeeping:job-reconcile" && e.JobID == string(id) && e.PrincipalKind == "service" &&
			strings.HasPrefix(e.Reason, job.ReconcileName+": ") {
			n++
		}
	}

	return n
}

// checkStateChangedFilter proves that the filter is strict: it selects the jobs
// whose state changed before the time, so the time of the change itself
// selects none.
func checkStateChangedFilter(t *testing.T, h Harness, j *job.Job) {
	t.Helper()

	queued := job.Filter{
		Namespace: "", UnitID: "", States: []job.State{job.StateQueued}, Limit: 0, After: "",
		StateChangedBefore: j.StateChangedAt, StateChangedAfter: time.Time{},
	}
	if got, err := h.Jobs.List(t.Context(), queued); err != nil || len(got.Jobs) != 0 {
		t.Fatalf("List before the state change = %v, %v; want none", ids(got.Jobs), err)
	}

	queued.StateChangedBefore = j.StateChangedAt.Add(smallestStep)
	if got, err := h.Jobs.List(t.Context(), queued); err != nil || len(got.Jobs) != 1 || got.Jobs[0].ID != j.ID {
		t.Fatalf("List after the state change = %v, %v; want %s", ids(got.Jobs), err, j.ID)
	}

	// StateChangedAfter is strict too: the time of the change itself selects
	// none, and a time before it selects the job.
	since := job.Filter{
		Namespace: "", UnitID: "", States: nil, Limit: 0, After: "",
		StateChangedBefore: time.Time{}, StateChangedAfter: j.StateChangedAt,
	}
	if got, err := h.Jobs.List(t.Context(), since); err != nil || slices.Contains(ids(got.Jobs), j.ID) {
		t.Fatalf("List of changes after the state change = %v, %v; want no %s", ids(got.Jobs), err, j.ID)
	}

	since.StateChangedAfter = j.StateChangedAt.Add(-smallestStep)
	if got, err := h.Jobs.List(t.Context(), since); err != nil || !slices.Contains(ids(got.Jobs), j.ID) {
		t.Fatalf("List of changes before the state change = %v, %v; want %s", ids(got.Jobs), err, j.ID)
	}
}

// testDispatchClearsReason proves that a dispatched job does not show why it waited
// before: the reason of a replan or of an approval wait is not true for it.
func testDispatchClearsReason(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	stale := planned(t, h, f, "", time.Now())

	c := change(&stale, job.EventReplan)
	c.Reason = "the plan is stale"

	again := apply(t, h, f, c)
	if again.Reason != c.Reason {
		t.Fatalf("reason after the replan = %q, want %q", again.Reason, c.Reason)
	}

	apply(t, h, f, dispatch(&again))

	got, err := h.Jobs.Get(t.Context(), again.ID)
	if err != nil || got.State != job.StateDispatched || got.Reason != "" {
		t.Fatalf("after the dispatch = %s with the reason %q, %v; want no reason", got.State, got.Reason, err)
	}
}

func testStateChangedAt(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)

	if j.StateChangedAt.IsZero() || j.StateChangedAt.After(j.UpdatedAt) {
		t.Fatalf("a new job has the state change time %v and the update time %v", j.StateChangedAt, j.UpdatedAt)
	}

	checkStateChangedFilter(t, h, &j)

	pause(t, clockStep)

	// A write that keeps the state moves the update time and not the time of
	// the state change: the replan of a queued job is such a write.
	stale := planned(t, h, f, "", time.Now())
	again := apply(t, h, f, change(&stale, job.EventReplan))

	if p := again.Phases[0]; len(p.Earlier) != 1 || p.Earlier[0].Claims != stale.Phases[0].Claims {
		t.Fatalf("plan phase after a replan = %+v, want the record of the attempt before", p)
	}

	if !again.StateChangedAt.Equal(stale.StateChangedAt) || !again.UpdatedAt.After(stale.UpdatedAt) {
		t.Fatalf("replan of a queued job: state change time %v then %v, update time %v then %v; want the state "+
			"change time kept and the update time moved", stale.StateChangedAt, again.StateChangedAt,
			stale.UpdatedAt, again.UpdatedAt)
	}

	moved := apply(t, h, f, dispatch(&j))
	if moved.State != job.StateDispatched || !moved.StateChangedAt.After(j.StateChangedAt) {
		t.Fatalf("dispatch = %s with the state change time %v after %v; want a later time", moved.State,
			moved.StateChangedAt, j.StateChangedAt)
	}

	got, err := h.Jobs.Get(t.Context(), j.ID)
	if err != nil || !got.StateChangedAt.Equal(moved.StateChangedAt) {
		t.Fatalf("Get = state change time %v, %v; want %v", got.StateChangedAt, err, moved.StateChangedAt)
	}
}

func testReconcileLocked(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	lockUnit(t, h, f)

	j := newJob(f.unit, job.OperationRefresh, "")
	j.Wait = job.WaitLocked
	queued := create(t, h, f, j, nil)

	waitsAt(t, h, f, queued.ID, job.WaitHold{Reason: job.WaitLocked, For: "unit"})

	unlockUnit(t, h, f)

	res := runReconcile(t, h, 0)
	if res.Dispatched != 1 {
		t.Fatalf("reconcile after the unlock = %+v; want one dispatch", res)
	}

	got, err := h.Jobs.Get(t.Context(), queued.ID)
	if err != nil || got.State != job.StateDispatched || got.Phases[0].Operation == "" {
		t.Fatalf("job after the dispatch = %s, operation %q, %v; want dispatched with an operation", got.State,
			got.Phases[0].Operation, err)
	}

	if got.Wait != job.WaitNone || got.WaitsFor != "" {
		t.Fatalf("wait after the dispatch = %q for %q, want none", got.Wait, got.WaitsFor)
	}

	const entries = 2
	if n := reconcileEntries(t, h, f, queued.ID); n != entries {
		t.Fatalf("the wait and the dispatch wrote %d audit entries of the reconcile, want %d", n, entries)
	}
}

// testReconcileFrozen checks that a job in a freeze shows the freeze. Each pass
// writes one denial. Only a new holder changes the job.
func testReconcileFrozen(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	queued := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)

	first := freeze(t, h, f)
	waitsAt(t, h, f, queued.ID, job.WaitHold{Reason: job.WaitFrozen, For: first.ID})

	e := entry(f.unit, job.ActionNamespaceManageFreezes)
	if err := h.Freezes.EndFreeze(t.Context(), first.ID, "bo", f.fence, e); err != nil {
		t.Fatalf("EndFreeze = %v", err)
	}

	second := freeze(t, h, f)
	waitsAt(t, h, f, queued.ID, job.WaitHold{Reason: job.WaitFrozen, For: second.ID})
}

// testReconcileFrozenAfterReplan checks that a job that waits in the same freeze after
// a new plan phase gets a denial in each pass.
func testReconcileFrozenAfterReplan(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	waiting := planned(t, h, f, "1", time.Now())
	hold := job.WaitHold{Reason: job.WaitFrozen, For: freeze(t, h, f).ID}

	waitsAt(t, h, f, waiting.ID, hold)

	cur := jobOf(t, h, waiting.ID)
	cur = apply(t, h, f, change(&cur, job.EventReplan))
	cur = apply(t, h, f, dispatch(&cur))
	cur = claimed(t, h, f, &cur, "runner-1")

	if cur = apply(t, h, f, change(&cur, job.EventPhaseDone)); cur.Current != 1 || cur.Wait != job.WaitNone {
		t.Fatalf("job after the new plan phase is at phase %d and waits at %q; want phase 1 and no wait",
			cur.Current, cur.Wait)
	}

	waitsAt(t, h, f, waiting.ID, hold)
}

// testReconcileNewHolder checks that a job shows the lock after the unit is free,
// and that this change has its own entry.
func testReconcileNewHolder(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	holder := runApplyPhase(t, h, f)
	waiting := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)

	waitsAt(t, h, f, waiting.ID, job.WaitHold{Reason: job.WaitUnitBusy, For: string(holder.ID)})
	apply(t, h, f, change(&holder, job.EventCancel))
	lockUnit(t, h, f)
	waitsAt(t, h, f, waiting.ID, job.WaitHold{Reason: job.WaitLocked, For: "unit"})

	held := jobOf(t, h, waiting.ID)
	if got := apply(t, h, f, change(&held, job.EventCancel)); got.Wait != job.WaitNone || got.WaitsFor != "" {
		t.Fatalf("canceled job waits at %q for %q, want none", got.Wait, got.WaitsFor)
	}
}

// waitsAt runs the reconcile two times, and fails t unless the queued job id waits
// and shows the wait want. The first run writes the wait with one entry, and the
// second run writes only a freeze denial if a freeze holds the job.
func waitsAt(t *testing.T, h Harness, f fixture, id job.ID, want job.WaitHold) {
	t.Helper()

	before := reconcileEntries(t, h, f, id)
	version := jobOf(t, h, id).Version + 1
	reason := freezeDenial + want.For
	audits := freezeCounts(t, h, f, id, reason)

	r := waitReconciler(t, h, h.Jobs, AllowAll{}, time.Now())
	for run := range freezePasses {
		checkWaiting(t, r)

		got, err := h.Jobs.Get(t.Context(), id)
		if err != nil || got.State != job.StateQueued || got.Wait != want.Reason || got.WaitsFor != want.For {
			t.Fatalf("job after reconcile %d = %s, waits at %q for %q, %v; want queued at %q for %q", run, got.State,
				got.Wait, got.WaitsFor, err, want.Reason, want.For)
		}

		if got.Version != version {
			t.Fatalf("version after a wait = %d, want %d", got.Version, version)
		}

		entries := 1
		if want.Reason == job.WaitFrozen {
			entries += run
			audits.checkNext(t, freezeCounts(t, h, f, id, reason))
		}

		if n := reconcileEntries(t, h, f, id) - before; n != entries {
			t.Fatalf("reconcile %d: the wait wrote %d audit entries in all, want %d", run, n, entries)
		}
	}
}

func testReconcileUnitBusy(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	holder := runApplyPhase(t, h, f)
	waiting := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)

	waitsAt(t, h, f, waiting.ID, job.WaitHold{Reason: job.WaitUnitBusy, For: string(holder.ID)})

	apply(t, h, f, change(&holder, job.EventCancel))

	if res := runReconcile(t, h, 0); res.Dispatched != 1 {
		t.Fatalf("reconcile after the unit is free = %+v; want one dispatch", res)
	}

	assertState(t, h, waiting.ID, job.StateDispatched)
}

func testReconcileGate(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := newJob(f.unit, job.OperationRefresh, "")
	j.Phases[0].Gates = []job.Gate{{
		Type: job.GateApproval, Name: "", Approvals: 1, Groups: nil, GroupIDs: nil, AllowSelf: false, Timeout: 0,
		BindPlan:  false,
		FreshAuth: gate.NoFreshAuth(),
		Users:     nil,
		UserIDs:   nil, MachineIDs: nil, HumansOnly: false,
		UnitOwners: false,
		Scope:      gate.Scope{},
	}}
	queued := create(t, h, f, j, nil)

	if res := runReconcile(t, h, 0); res.Gated != 1 || res.Dispatched != 0 {
		t.Fatalf("reconcile of a queued job with a closed gate = %+v; want one gated job", res)
	}

	assertState(t, h, queued.ID, job.StateAwaitingApproval)
}

func testReconcileApprovedGate(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := newJob(f.unit, job.OperationRefresh, "")
	j.Phases[0].Gates = []job.Gate{{
		Type: job.GateApproval, Name: "", Approvals: 1, Groups: nil, GroupIDs: nil, AllowSelf: false, Timeout: 0,
		BindPlan:  false,
		FreshAuth: gate.NoFreshAuth(),
		Users:     nil,
		UserIDs:   nil, MachineIDs: nil, HumansOnly: false,
		UnitOwners: false,
		Scope:      gate.Scope{},
	}}
	j.Phases[0].Approvals = []job.Approval{
		{
			Gate:    job.GateApproval,
			For:     []string{""},
			Subject: "bo",
			Agent:   "",
			Verdict: job.VerdictApprove,
			Comment: "",
			Plan:    nil,
			At:      time.Now().UTC(),
			Auth:    "",
			AuthAt:  time.Time{}, Credential: identity.CredentialSession, MachineID: "",
		},
	}
	queued := create(t, h, f, j, nil)

	// An approved job goes back to queued, and the reconcile dispatches it. It
	// does not send the job to approval again.
	if res := runReconcile(t, h, 0); res.Dispatched != 1 || res.Gated != 0 {
		t.Fatalf("reconcile of a queued job with an approved gate = %+v; want one dispatch", res)
	}

	assertState(t, h, queued.ID, job.StateDispatched)
}

// testReconcileConfirmationOff and testReconcileConfirmationOn prove that the
// reconcile dispatches a queued job whose only confirmation records auth none
// only while the setting is off. Each one stores its own job.
func testReconcileConfirmationOff(t *testing.T, h Harness) {
	t.Helper()

	res := confirmationNoneRun(t, h, freshstep.PolicyFunc(func(context.Context) bool { return false }))
	if res.Dispatched != 1 || res.Gated != 0 {
		t.Fatalf("reconcile with the setting off = %+v; want one dispatch", res)
	}
}

func testReconcileConfirmationOn(t *testing.T, h Harness) {
	t.Helper()

	res := confirmationNoneRun(t, h, freshstep.PolicyFunc(func(context.Context) bool { return true }))
	if res.Dispatched != 0 || res.Gated != 1 {
		t.Fatalf("reconcile with the setting on = %+v; want one gated job", res)
	}
}

// confirmationNoneRun stores a queued job whose only gate is a confirmation by
// its starter with auth none, and runs one reconcile with the guard of p.
func confirmationNoneRun(t *testing.T, h Harness, p freshstep.Policy) job.ReconcileResult {
	t.Helper()

	guard, err := job.NewFreshGuard(p)
	if err != nil {
		t.Fatalf("NewFreshGuard = %v", err)
	}

	f := setUp(t, h)
	j := newJob(f.unit, job.OperationRefresh, "")
	j.Phases[0].Gates = []job.Gate{{
		Type: job.GateConfirmation, Name: "", Approvals: 1, Groups: nil, GroupIDs: nil, AllowSelf: false, Timeout: 0,
		BindPlan:  false,
		FreshAuth: gate.NoFreshAuth(),
		Users:     nil,
		UserIDs:   nil, MachineIDs: nil, HumansOnly: false,
		UnitOwners: false,
		Scope:      gate.Scope{},
	}}
	j.Phases[0].Approvals = []job.Approval{{
		Gate:    job.GateConfirmation,
		For:     []string{""},
		Subject: j.StartedBy,
		Agent:   "",
		Verdict: job.VerdictApprove,
		Comment: "",
		Plan:    nil,
		At:      time.Now().UTC(),
		Auth:    job.ConfirmAuthNone,
		AuthAt:  time.Time{}, Credential: identity.CredentialSession, MachineID: "",
	}}
	queued := create(t, h, f, j, nil)

	res, err := reconcilerWithGuard(t, h, h.Jobs, 0, guard).Reconcile(t.Context())
	if err != nil {
		t.Fatalf("Reconcile = %v", err)
	}

	assertState(t, h, queued.ID, stateOf(res))

	return res
}

// stateOf returns the state that a queued job reaches after the reconcile res.
func stateOf(res job.ReconcileResult) job.State {
	if res.Dispatched == 1 {
		return job.StateDispatched
	}

	return job.StateAwaitingApproval
}

// allApprovers is the number of people that fill the three places of the two
// gates of testReconcileSeveralGates.
const allApprovers = 3

// testReconcileSeveralGates stores a queued job with a gate of two approvals
// and a gate of one, and the approvals of people, in this order: cy fills
// either gate, di only the first, and ed only the second. The job dispatches
// only when three distinct people fill the three slots.
func testReconcileSeveralGates(t *testing.T, h Harness, people ...string) {
	t.Helper()

	const first, second = "default/namespace/acme", "default"

	forOf := map[string][]string{"cy": {first, second}, "di": {first}, "ed": {second}}

	f := setUp(t, h)
	j := newJob(f.unit, job.OperationRefresh, "")
	j.Phases[0].Gates = severalGates()

	for _, who := range people {
		j.Phases[0].Approvals = append(j.Phases[0].Approvals, job.Approval{
			Gate:       job.GateApproval,
			For:        forOf[who],
			Subject:    who,
			Agent:      "",
			Verdict:    job.VerdictApprove,
			Comment:    "",
			Plan:       nil,
			At:         time.Now().UTC(),
			Auth:       "",
			AuthAt:     time.Time{},
			Credential: identity.CredentialSession,
			MachineID:  "",
		})
	}

	queued := create(t, h, f, j, nil)
	open := len(people) == allApprovers

	res := runReconcile(t, h, 0)
	if open && (res.Dispatched != 1 || res.Gated != 0) {
		t.Fatalf("reconcile with three people = %+v; want one dispatch", res)
	}

	if !open && (res.Dispatched != 0 || res.Gated != 1) {
		t.Fatalf("reconcile with %d people = %+v; want one gated job and no dispatch", len(people), res)
	}

	if open {
		assertState(t, h, queued.ID, job.StateDispatched)

		return
	}

	assertState(t, h, queued.ID, job.StateAwaitingApproval)
}

// windowReconcile runs one reconcile of h with the setting freshAuthEnabled and
// with d as the approval defaults of now.
func windowReconcile(t *testing.T, h Harness, fresh bool, d ...job.Gate) job.ReconcileResult {
	t.Helper()

	policy := freshstep.PolicyFunc(func(context.Context) bool { return fresh })

	guard, err := freshstep.NewGuard(policy, func(context.Context, string) error { return job.ErrAuthStale })
	if err != nil {
		t.Fatalf("NewGuard = %v", err)
	}

	r, err := job.NewReconciler(job.ReconcilerConfig{
		Reviews: nil,
		Recheck: func(context.Context, *job.Job) (job.Decision, error) {
			return job.Decision{
				Allow: true, Reason: "", PolicyVersion: "", Gates: map[job.PhaseKind][]job.Gate{job.PhaseApply: d},
			}, nil
		},
		Store:           h.Jobs,
		Principal:       HousekeepingPrincipal(t, "job-reconcile"),
		Authorizer:      AllowAll{},
		Namespaces:      h.Namespaces,
		QueueTimeout:    0,
		DispatchTimeout: 0,
		StateTimeout:    0,
		MaxPlanAge:      0,
		Approvers:       approverPolicy(),
		FreshGuard:      guard,
		DecidePlan:      gatesWith(gate.ResultAllow),
		Batch:           0,
		Now:             time.Now,
		Log:             nil,
	})
	if err != nil {
		t.Fatalf("NewReconciler = %v", err)
	}

	res, err := r.Reconcile(t.Context())
	if err != nil {
		t.Fatalf("Reconcile = %v", err)
	}

	return res
}

// The windows of the default of the window tests, in seconds.
const (
	longWindow  = 900
	shortWindow = 300
)

// windowDefault returns the approval default of one person with a window of
// seconds.
func windowDefault(seconds int) job.Gate {
	g := standardApprovalGates()[0]
	g.Name, g.Approvals, g.BindPlan = recheckName, 1, false
	g.FreshAuth = gate.FreshAuth{Set: true, Seconds: seconds}

	return g
}

// queuedWithStep creates a queued job behind the default with the long window.
// Its one approval has an MFA step that was age old at the approval.
func queuedWithStep(t *testing.T, h Harness, age time.Duration) job.ID {
	t.Helper()

	f := setUp(t, h)
	now := time.Now().UTC()
	j := newJob(f.unit, job.OperationRefresh, "")
	j.Phases[0].Gates = []job.Gate{windowDefault(longWindow)}
	j.Phases[0].Approvals = []job.Approval{{
		Gate: job.GateApproval, For: []string{recheckName}, Subject: "bo", Agent: "", Verdict: job.VerdictApprove,
		Comment: "", Plan: nil, At: now, Auth: job.ConfirmAuthMFA, AuthAt: now.Add(-age),
		Credential: identity.CredentialSession, MachineID: "",
	}}

	return create(t, h, f, j, nil).ID
}

// windowRun is one reconcile with the short window: the setting
// freshAuthEnabled, the wanted counts and the wanted state of the job after it.
type windowRun struct {
	fresh                     bool
	gated, opened, dispatched int
	state                     job.State
}

// checkWindowRun runs the reconcile of want and checks its result for the job
// id.
func checkWindowRun(t *testing.T, h Harness, id job.ID, want windowRun) {
	t.Helper()

	res := windowReconcile(t, h, want.fresh, windowDefault(shortWindow))
	if res.Gated != want.gated || res.Opened != want.opened || res.Dispatched != want.dispatched {
		t.Fatalf("reconcile = %+v, want %+v", res, want)
	}

	assertState(t, h, id, want.state)
}

// testReconcileWindowStillMet checks that a job goes on when its default got a
// shorter window that the recorded step meets. No verdict could move it.
func testReconcileWindowStillMet(t *testing.T, h Harness) {
	t.Helper()

	id := queuedWithStep(t, h, time.Minute)
	checkWindowRun(
		t,
		h,
		id,
		windowRun{fresh: true, gated: 1, opened: 0, dispatched: 0, state: job.StateAwaitingApproval},
	)
	checkWindowRun(t, h, id, windowRun{fresh: true, gated: 0, opened: 1, dispatched: 1, state: job.StateDispatched})
}

// testReconcileWindowSettingOff checks that a job whose step is too old for the
// shorter window waits while the setting is on, and goes on when it is off.
func testReconcileWindowSettingOff(t *testing.T, h Harness) {
	t.Helper()

	id := queuedWithStep(t, h, shortWindow*time.Second+time.Minute)
	checkWindowRun(
		t,
		h,
		id,
		windowRun{fresh: true, gated: 1, opened: 0, dispatched: 0, state: job.StateAwaitingApproval},
	)
	checkWindowRun(
		t,
		h,
		id,
		windowRun{fresh: true, gated: 0, opened: 0, dispatched: 0, state: job.StateAwaitingApproval},
	)
	checkWindowRun(t, h, id, windowRun{fresh: false, gated: 0, opened: 1, dispatched: 1, state: job.StateDispatched})
}

// testReconcileWindowMachine checks that the approval of a named machine opens a
// gate with no window, and that it stops counting when the default gets one,
// also while the setting is off: a machine has no sign-in step.
func testReconcileWindowMachine(t *testing.T, h Harness) {
	t.Helper()

	const bot = "deploy-bot"

	id := serviceID(t, h, bot)
	open := windowDefault(shortWindow)
	open.Name, open.FreshAuth, open.MachineIDs = recheckScoped, gate.NoFreshAuth(), []string{id}
	windowed := open
	windowed.FreshAuth = gate.FreshAuth{Set: true, Seconds: shortWindow}

	f := setUp(t, h)

	for _, tc := range []struct {
		name    string
		now     *job.Gate
		fresh   bool
		waiting bool
	}{
		{"no window", &open, true, false},
		{"a window", &windowed, true, true},
		{"a window with the setting off", &windowed, false, true},
	} {
		j := newJob(f.unit, job.OperationRefresh, "")
		j.Phases[0].Gates = []job.Gate{open}
		j.Phases[0].Approvals = []job.Approval{{
			Gate: job.GateApproval, For: []string{open.Name}, Subject: bot, Agent: "",
			Verdict: job.VerdictApprove, Comment: "", Plan: nil, At: time.Now().UTC(), Auth: "", AuthAt: time.Time{},
			Credential: identity.CredentialAccessToken, MachineID: id,
		}}
		queued := create(t, h, f, j, nil)

		// The second run must not open the gate again.
		for range 2 {
			windowReconcile(t, h, tc.fresh, *tc.now)
		}

		want := job.StateDispatched
		if tc.waiting {
			want = job.StateAwaitingApproval
		}

		got, err := h.Jobs.Get(t.Context(), queued.ID)
		if err != nil || got.State != want {
			t.Fatalf("%s: job = %s, %v; want %s", tc.name, got.State, err, want)
		}

		apply(t, h, f, change(&got, job.EventCancel))
	}
}

// Membership decides which gates the approval fills at approval time.
func testReconcileApproverLeftGroup(t *testing.T, h Harness) {
	t.Helper()

	const subject, group = "cy", "platform"

	ctx := t.Context()
	f := setUp(t, h)

	id, err := h.Domain.CreateGroupWithMember(ctx, group, subject)
	if err != nil {
		t.Fatalf("create approver group: %v", err)
	}

	gates := standardApprovalGates()
	gates[0].Name = "default/namespace/acme/platform"
	gates[0].Approvals = 1
	gates[0].Groups = []string{group}
	gates[0].GroupIDs = []string{id}

	j := awaitingApprovalWith(t, h, f, approvalSpec{op: job.OperationApply, key: "", gates: gates})
	approved := apply(t, h, f, verdictFor(&j, subject, job.EventApproved, gates[0].Name))
	checkApprovals(t, "group member", &approved, approvalsWant{
		state: job.StateQueued, count: onePerson, status: job.GateOpen,
	})

	if err := h.Domain.RemoveGroupMember(ctx, id, subject); err != nil {
		t.Fatalf("remove approver: %v", err)
	}

	if res := runReconcile(t, h, 0); res.Dispatched != 1 || res.Gated != 0 {
		t.Fatalf("reconcile after the approver left = %+v, want one dispatch", res)
	}

	assertState(t, h, j.ID, job.StateDispatched)
}

func testReconcileStalePlan(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	old := writeState(t, h, f, false)
	current := writeState(t, h, f, false)

	stale := planned(t, h, f, old, time.Now())

	if res := runReconcile(t, h, 0); res.Replanned != 1 || res.Dispatched != 0 {
		t.Fatalf("reconcile of a job with a stale plan = %+v; want one replan", res)
	}

	got, err := h.Jobs.Get(t.Context(), stale.ID)
	if err != nil || got.State != job.StateQueued || got.Current != 0 || got.Phases[0].Plan != nil {
		t.Fatalf("job after the replan = %s, phase %d, plan %+v, %v; want queued at the plan phase with no plan",
			got.State, got.Current, got.Phases[0].Plan, err)
	}

	apply(t, h, f, change(&got, job.EventCancel))

	fresh := planned(t, h, f, current, time.Now())

	if res := runReconcile(t, h, 0); res.Dispatched != 1 {
		t.Fatalf("reconcile of a job with a fresh plan = %+v; want one dispatch", res)
	}

	assertState(t, h, fresh.ID, job.StateDispatched)
}

// testReconcileReplanReason proves that the replan of a stale plan names the
// state version that the plan read and the current one, in the reason of the
// job and in the reason of the audit entry of the replan.
func testReconcileReplanReason(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	old := writeState(t, h, f, false)
	current := writeState(t, h, f, false)

	// The plan read old while the unit is at current. The plan time is the
	// zero time, so the plan is stale by its age too: the stale check reads
	// the version first, so the reason names the two versions.
	stale := planned(t, h, f, old, time.Time{})

	if res := runReconcile(t, h, 0); res.Replanned != 1 || res.Dispatched != 0 {
		t.Fatalf("reconcile of a job with a stale plan = %+v; want one replan", res)
	}

	got, err := h.Jobs.Get(t.Context(), stale.ID)
	if err != nil {
		t.Fatalf("Get = %v", err)
	}

	if !strings.Contains(got.Reason, old) || !strings.Contains(got.Reason, current) {
		t.Fatalf("reason after the replan = %q; want it to name %s and %s", got.Reason, old, current)
	}

	if reason := replanReason(t, h, f, stale.ID); !strings.Contains(reason, old) ||
		!strings.Contains(reason, current) {
		t.Fatalf("audit reason of the replan = %q; want it to name %s and %s", reason, old, current)
	}
}

// replanReason returns the reason of the audit entry that the reconcile wrote
// for the job id, and fails t when the run wrote none.
func replanReason(t *testing.T, h Harness, f fixture, id job.ID) string {
	t.Helper()

	entries, err := h.Domain.AuditEntries(t.Context(), f.fence.Namespace)
	if err != nil {
		t.Fatalf("AuditEntries = %v", err)
	}

	for i := range entries {
		e := &entries[i]
		if e.JobID == string(id) && strings.HasPrefix(e.Reason, job.ReconcileName+": ") {
			return e.Reason
		}
	}

	t.Fatalf("no audit entry of the reconcile for job %s", id)

	return ""
}

// testReconcileNoPlan proves that a job whose plan phase stored no plan ends
// failed with the reason job.ReasonNoPlan, once, and that no run of the
// reconcile sends it back to its plan phase.
func testReconcileNoPlan(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	j := newJob(f.unit, job.OperationApply, "")
	j.Current = 1
	j.Phases[0].StateVersion = ""
	noPlan := create(t, h, f, j, nil)

	if res := runReconcile(t, h, 0); res.Ended != 1 || res.Replanned != 0 || res.Dispatched != 0 {
		t.Fatalf("reconcile of a job whose plan phase stored no plan = %+v; want one ended job and no replan", res)
	}

	got, err := h.Jobs.Get(t.Context(), noPlan.ID)
	if err != nil || got.State != job.StateFailed || got.Reason != job.ReasonNoPlan || got.Current != 1 {
		t.Fatalf("job after the reconcile = %s, phase %d, reason %q, %v; want failed at the apply phase with %q",
			got.State, got.Current, got.Reason, err, job.ReasonNoPlan)
	}

	checkNoLaterChange(t, h)

	if n := reconcileEntries(t, h, f, noPlan.ID); n != 1 {
		t.Fatalf("reconcile audit entries for the job = %d, want 1", n)
	}
}

// testReconcileUnitGone proves that a queued job whose unit left the inventory
// ends failed with the reason job.ReasonUnitGone, once, and that the job of
// another unit starts in the same run.
func testReconcileUnitGone(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	unit, err := h.Domain.CreateUnit(t.Context(), f.fence, "pulumi", "web/gone")
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}

	gone := create(t, h, f, newJob(unit, job.OperationRefresh, ""), nil)
	other := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)

	if err = h.Domain.RemoveUnit(t.Context(), f.fence, unit); err != nil {
		t.Fatalf("RemoveUnit = %v", err)
	}

	if res := runReconcile(t, h, 0); res.Ended != 1 || res.Dispatched != 1 || res.Failed != 0 {
		t.Fatalf("reconcile of a job whose unit is gone = %+v; want one ended and one dispatched job", res)
	}

	got, err := h.Jobs.Get(t.Context(), gone.ID)
	if err != nil || got.State != job.StateFailed || got.Reason != job.ReasonUnitGone {
		t.Fatalf("job after the reconcile = %s, reason %q, %v; want failed with %q",
			got.State, got.Reason, err, job.ReasonUnitGone)
	}

	assertState(t, h, other.ID, job.StateDispatched)
	checkNoLaterChange(t, h)

	if n := reconcileEntries(t, h, f, gone.ID); n != 1 {
		t.Fatalf("reconcile audit entries for the job = %d, want 1", n)
	}
}

// checkNoLaterChange runs the reconcile twice and proves that it changes
// nothing: a failed job is final, so it never plans again.
func checkNoLaterChange(t *testing.T, h Harness) {
	t.Helper()

	for range 2 {
		if res := runReconcile(t, h, 0); res.Ended != 0 || res.Replanned != 0 || res.Dispatched != 0 {
			t.Fatalf("later reconcile = %+v; want no change", res)
		}
	}
}

// expiryFixture holds one job for each timeout of the reconcile, each on its
// own unit.
type expiryFixture struct {
	queued     job.Job
	dispatched job.Job
	awaiting   job.Job
}

// newExpiryFixture makes a locked queued job, a dispatched job that no runner
// claimed and a delivered write-back job that waits for its state version.
func newExpiryFixture(t *testing.T, h Harness, f fixture) expiryFixture {
	t.Helper()

	dns, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", "dns")
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}

	db, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", "db")
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}

	lockUnit(t, h, f)

	q := newJob(f.unit, job.OperationRefresh, "")
	q.Wait = job.WaitLocked

	d := newJob(dns, job.OperationRefresh, "")

	return expiryFixture{
		queued:     create(t, h, f, q, nil),
		dispatched: create(t, h, f, d, dispatchOf(d)),
		awaiting:   deliver(t, h, f, db, job.DeliveryReviewRequest),
	}
}

// reviewedCase is a job past its timeout with a review request in one state. unit is
// the number of its unit.
type reviewedCase struct {
	read   func(j *job.Job) (job.Change, bool, error)
	want   job.State
	reason string
	unit   int
}

func (tc *reviewedCase) run(t *testing.T, h Harness, f fixture) {
	t.Helper()

	unit, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", unitName(tc.unit))
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}

	j := deliver(t, h, f, unit, job.DeliveryReviewRequest)

	cfg := reconcilerConfigOf(t, h, h.Jobs, job.DefaultStateTimeout+time.Hour, freshstep.Guard{})
	cfg.Reviews = func(_ context.Context, j *job.Job) (job.Change, bool, error) { return tc.read(j) }

	r, err := job.NewReconciler(cfg)
	if err != nil {
		t.Fatalf("NewReconciler = %v", err)
	}

	if _, err = r.Reconcile(t.Context()); err != nil {
		t.Fatalf("case %d: Reconcile = %v", tc.unit, err)
	}

	got := jobOf(t, h, j.ID)
	if got.State != tc.want || !strings.Contains(got.Reason, tc.reason) {
		t.Errorf("case %d: job = %s, %q; want %s with %q", tc.unit, got.State, got.Reason, tc.want, tc.reason)
	}

	if tc.want == job.StateAwaitingState &&
		(got.Delivery.MergedAt.IsZero() || !got.StateChangedAt.After(j.StateChangedAt)) {
		t.Errorf("case %d: merged at %s, timeout from %s; want a merge and a later time than %s", tc.unit,
			got.Delivery.MergedAt, got.StateChangedAt, j.StateChangedAt)
	}
}

// testReconcileReviewed expires jobs whose review request a person merged or closed
// with no event. A merge keeps the job and starts its timeout again.
func testReconcileReviewed(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	var none job.Change

	rejected := func(reason string) func(j *job.Job) (job.Change, bool, error) {
		return func(j *job.Job) (job.Change, bool, error) { return job.ReviewRejected(j, reason), true, nil }
	}

	tests := []reviewedCase{
		{func(j *job.Job) (job.Change, bool, error) {
			return job.ReviewMerged(j, j.Delivery.DeliveredAt.Add(time.Second)), true, nil
		}, job.StateAwaitingState, "", 0},
		{rejected(job.ReasonReviewClosed), job.StateRejected, job.ReasonReviewClosed, 0},
		{rejected(job.ReasonReviewMismatched), job.StateRejected, job.ReasonReviewMismatched, 0},
		{
			func(*job.Job) (job.Change, bool, error) { return none, false, nil },
			job.StateExpired,
			"more than",
			0,
		},
		{func(*job.Job) (job.Change, bool, error) {
			return none, false, errReviewRead
		}, job.StateExpired, "could not read the review request", 0},
	}

	for i := range tests {
		tests[i].unit = i
		tests[i].run(t, h, f)
	}
}

// testReconcileSlowReviews proves that a slow Git host holds back a run for one read,
// and that the next run goes on with the next job.
func testReconcileSlowReviews(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for i := range 2 {
		unit, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", unitName(i))
		if err != nil {
			t.Fatalf("CreateUnit = %v", err)
		}

		deliver(t, h, f, unit, job.DeliveryReviewRequest)
	}

	cfg := reconcilerConfigOf(t, h, h.Jobs, 0, freshstep.Guard{})
	now := time.Now().Add(job.DefaultStateTimeout + time.Hour)
	cfg.Now = func() time.Time { return now }

	reads := 0
	cfg.Reviews = func(context.Context, *job.Job) (job.Change, bool, error) {
		reads++
		now = now.Add(time.Minute)

		var none job.Change

		return none, false, errReviewRead
	}

	r, err := job.NewReconciler(cfg)
	if err != nil {
		t.Fatalf("NewReconciler = %v", err)
	}

	for run := 1; run <= 2; run++ {
		res, err := r.Reconcile(t.Context())
		if err != nil || reads != run || res.Expired != 1 {
			t.Fatalf("run %d = %d reads and %d expired jobs, %v; want %d reads and one job", run, reads, res.Expired,
				err, run)
		}
	}
}

// deniedReads is an authorizer that denies each action.
type deniedReads struct{ AllowAll }

func (deniedReads) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return identity.ErrDenied
}

// testReconcileReviewDenied proves that a reconcile with no permission on the unit
// makes no call to the Git host and does not change the job.
func testReconcileReviewDenied(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := deliver(t, h, f, f.unit, job.DeliveryReviewRequest)

	cfg := reconcilerConfigOf(t, h, h.Jobs, job.DefaultStateTimeout+time.Hour, freshstep.Guard{})
	cfg.Authorizer = deniedReads{AllowAll{}}
	cfg.Reviews = func(_ context.Context, j *job.Job) (job.Change, bool, error) {
		t.Error("the reconcile read the review request with no permission")

		return job.ReviewRejected(j, job.ReasonReviewClosed), true, nil
	}

	r, err := job.NewReconciler(cfg)
	if err != nil {
		t.Fatalf("NewReconciler = %v", err)
	}

	// The result of the run counts the denial. Only the job matters here.
	if _, err = r.Reconcile(t.Context()); err != nil {
		t.Logf("Reconcile = %v", err)
	}

	if got := jobOf(t, h, j.ID); got.State != job.StateAwaitingState {
		t.Errorf("job = %s, want awaiting-state", got.State)
	}
}

func testReconcileExpires(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	fx := newExpiryFixture(t, h, f)

	// Past the longest timeout, every job is past its own.
	res := runReconcile(t, h, job.DefaultStateTimeout+time.Hour)
	if res.Expired != expiryJobs {
		t.Fatalf("reconcile past every timeout = %+v; want three expired jobs", res)
	}

	for _, id := range []job.ID{fx.queued.ID, fx.dispatched.ID, fx.awaiting.ID} {
		got, err := h.Jobs.Get(t.Context(), id)
		if err != nil || got.State != job.StateExpired || !strings.Contains(got.Reason, "more than") {
			t.Fatalf("job %s after the reconcile = %s, %q, %v; want expired with the reason", id, got.State,
				got.Reason, err)
		}

		if n := reconcileEntries(t, h, f, id); n != 1 {
			t.Fatalf("the expiry of %s wrote %d audit entries of the reconcile, want 1", id, n)
		}
	}

	// The operation of the expired dispatched job stays pending: the claimer
	// that takes it ends it, as the case of the claimer proves.
	op, err := h.Durable.Get(t.Context(), durable.ID(fx.dispatched.Phases[0].Operation))
	if err != nil || op.State != durable.StatePending {
		t.Fatalf("operation of the expired dispatched job = %s, %v; want pending", op.State, err)
	}

	if !followUp(t, h, fx.awaiting.ID, job.KindAbandon) {
		t.Fatalf("expiry of a delivered job started no %s operation", job.KindAbandon)
	}
}

func testReconcileNotYet(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	fx := newExpiryFixture(t, h, f)

	// A little less than the shortest timeout (the dispatch timeout): no job is
	// past a timeout.
	if res := runReconcile(t, h, job.DefaultDispatchTimeout-time.Hour); res.Expired != 0 {
		t.Fatalf("reconcile before every timeout = %+v; want no expired job", res)
	}

	assertState(t, h, fx.queued.ID, job.StateQueued)
	assertState(t, h, fx.dispatched.ID, job.StateDispatched)
	assertState(t, h, fx.awaiting.ID, job.StateAwaitingState)

	// Past the dispatch timeout and before the queue timeout: only the
	// dispatched job expires.
	if res := runReconcile(t, h, job.DefaultDispatchTimeout+time.Hour); res.Expired != 1 {
		t.Fatalf("reconcile past the dispatch timeout = %+v; want one expired job", res)
	}

	assertState(t, h, fx.queued.ID, job.StateQueued)
	assertState(t, h, fx.dispatched.ID, job.StateExpired)
	assertState(t, h, fx.awaiting.ID, job.StateAwaitingState)
}

func testReconcileOrphans(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	live := runApplyPhase(t, h, f)
	claimOp(t, h, "runner-1", job.RunnerKind(live.Spec.Pool), time.Minute)
	live = claimed(t, h, f, &live, "runner-1")

	other, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", "dns")
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}

	lost := newJob(other, job.OperationRefresh, "")
	lost = new(create(t, h, f, lost, dispatchOf(lost)))

	// The operation of lost ends with no change of its job, as after a durable
	// failure at the limit of expired claims.
	if err = h.Durable.Cancel(t.Context(), durable.ID(lost.Phases[0].Operation)); err != nil {
		t.Fatalf("durable Cancel = %v", err)
	}

	if res := runReconcile(t, h, 0); res.Ended != 1 || res.Expired != 0 {
		t.Fatalf("reconcile with one orphan = %+v; want one ended job", res)
	}

	got, err := h.Jobs.Get(t.Context(), lost.ID)
	if err != nil || got.State != job.StateFailed || got.Reason == "" {
		t.Fatalf("orphan after the reconcile = %s, %q, %v; want failed with a reason", got.State, got.Reason, err)
	}

	if n := reconcileEntries(t, h, f, lost.ID); n != 1 {
		t.Fatalf("the end of the orphan wrote %d audit entries of the reconcile, want 1", n)
	}

	assertState(t, h, live.ID, job.StateRunning)

	if orphans, damaged, err := h.Jobs.Orphans(t.Context(), orphanPage); err != nil || len(orphans) != 0 ||
		len(damaged) != 0 {
		t.Fatalf("Orphans after the reconcile = %v, %v; want none", orphanIDs(orphans), err)
	}
}

func testReconcileTwice(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	lockUnit(t, h, f)

	j := newJob(f.unit, job.OperationRefresh, "")
	j.Wait = job.WaitLocked
	queued := create(t, h, f, j, nil)

	runReconcile(t, h, job.DefaultQueueTimeout+time.Hour)
	assertState(t, h, queued.ID, job.StateExpired)

	var none job.ReconcileResult

	if res := runReconcile(t, h, job.DefaultQueueTimeout+time.Hour); res != none {
		t.Fatalf("second reconcile = %+v; want no change", res)
	}
}

// concurrentJobs is the number of queued jobs of the concurrent case.
const concurrentJobs = 6

func testReconcileConcurrent(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	// Plan jobs do not hold the unit, so all of them can dispatch.
	queued := make([]job.ID, 0, concurrentJobs)
	for range concurrentJobs {
		queued = append(queued, create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil).ID)
	}

	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		total   int
		failure error
	)

	// Both reconcilers wait at a barrier, so that they begin together. The
	// second dispatch of a job loses on the version or the state of the job
	// (ErrConflict or ErrTransition), and the reconcile counts it as skipped.
	start := make(chan struct{})

	for range 2 {
		wg.Go(func() {
			<-start

			res, err := reconciler(t, h, 0).Reconcile(t.Context())

			mu.Lock()
			defer mu.Unlock()

			total += res.Dispatched
			failure = errors.Join(failure, err)
		})
	}

	close(start)
	wg.Wait()

	// The property: each job is dispatched once and has one audit entry of the
	// reconcile, whichever reconciler won.
	if failure != nil || total != concurrentJobs {
		t.Fatalf("two parallel reconciles dispatched %d jobs, error %v; want %d dispatches, one for each job",
			total, failure, concurrentJobs)
	}

	for _, id := range queued {
		got, err := h.Jobs.Get(t.Context(), id)
		if err != nil || got.State != job.StateDispatched || got.Phases[0].Operation == "" {
			t.Fatalf("job %s = %s, %v; want dispatched with one operation", id, got.State, err)
		}

		if n := reconcileEntries(t, h, f, id); n != 1 {
			t.Fatalf("job %s has %d audit entries of the reconcile, want 1", id, n)
		}
	}
}

// failingOrphans is a job store whose read of the orphans fails.
type failingOrphans struct {
	job.Store
}

var (
	errReviewRead = errors.New("the Git host does not answer")
	errOrphanRead = errors.New("the read of the orphans failed")
	errNoDenier   = errors.New("the job store records no denied change")
)

// DenyStart implements job.StartDenier with the store under the wrapper.
func (f failingOrphans) DenyStart(ctx context.Context, fence namespace.Fence, e audit.Entry) error {
	d, ok := f.Store.(job.StartDenier)
	if !ok {
		return errNoDenier
	}

	return d.DenyStart(ctx, fence, e)
}

// Orphans implements job.Store.
func (failingOrphans) Orphans(context.Context, int) ([]job.Orphan, []job.DamagedRow, error) {
	return nil, nil, errOrphanRead
}

func testReconcileOrphanReadFails(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	fx := newExpiryFixture(t, h, f)

	r := reconcilerOver(t, h, failingOrphans{Store: h.Jobs}, job.DefaultQueueTimeout+time.Hour)

	res, err := r.Reconcile(t.Context())
	if err != nil || res.Failed != 1 || res.Expired != 2 {
		t.Fatalf(
			"Reconcile with a failed read of the orphans = %+v, %v; want two expired jobs and one failure",
			res,
			err,
		)
	}

	assertState(t, h, fx.queued.ID, job.StateExpired)
	assertState(t, h, fx.dispatched.ID, job.StateExpired)
	assertState(t, h, fx.awaiting.ID, job.StateAwaitingState)
}

const (
	recheckName   = "default"
	recheckOther  = "other"
	recheckScoped = "default/namespace/acme"
)

// defaultStore is the capability that the suite requires from each adapter.
// The reconcile tests also exercise the write through the production port.
type defaultStore interface {
	RequireDefaults(
		ctx context.Context,
		expected *job.Job,
		defaults []job.Gate,
		fence namespace.Fence,
		e audit.Entry,
	) error
}

func testRequireDefaults(t *testing.T, h Harness) {
	t.Helper()
	f := setUp(t, h)
	j := newJob(f.unit, job.OperationRefresh, "")
	store, ok := h.Jobs.(defaultStore)
	if !ok {
		t.Fatal("missing default store")
	}
	g := standardApprovalGates()[0]
	g.Name = recheckName
	g.BindPlan = false
	g.Approvals = 1
	j.Phases[0].Gates = []job.Gate{g}
	j.Phases[0].Approvals = []job.Approval{
		{
			Gate:    job.GateApproval,
			For:     []string{recheckName},
			Subject: "bo",
			Verdict: job.VerdictApprove,
			At: time.Unix(0, 0).
				UTC(),
			Agent:      "",
			Auth:       "",
			AuthAt:     time.Time{},
			Credential: identity.CredentialSession,
			MachineID:  "",
			Comment:    "",
			Plan:       nil,
		},
	}
	stored := create(t, h, f, j, nil)
	q, err := h.Jobs.Get(t.Context(), stored.ID)
	if err != nil {
		t.Fatal(err)
	}
	e := entry(f.unit, job.ActionUnitRunApply)
	e.JobID = string(q.ID)
	e.ObjectID = f.unit.UnitID()
	e.Reason = job.ReasonApprovalDefault
	g.Approvals = 2
	checkDefaultConflicts(t, store, &q, &g, f)
	if err = store.RequireDefaults(t.Context(), &q, []job.Gate{g}, f.fence, e); err != nil {
		t.Fatal(err)
	}
	if err = store.RequireDefaults(t.Context(), &q, []job.Gate{g}, f.fence, e); !errors.Is(err, job.ErrConflict) {
		t.Fatalf("replay: %v", err)
	}
	checkRaisedDefault(t, h, &q)

	if h.Outbox != nil {
		assertNotices(t, h, "acme", notify.JobAwaitingApproval)
	}
}

func checkRaisedDefault(t *testing.T, h Harness, q *job.Job) {
	t.Helper()
	got, err := h.Jobs.Get(t.Context(), q.ID)
	if err != nil || got.Version != q.Version+1 || got.State != job.StateAwaitingApproval ||
		got.Reason != job.ReasonApprovalDefault ||
		len(got.Phases[0].Gates) != 1 ||
		got.Phases[0].Gates[0].Approvals != needApprovals ||
		len(got.Phases[0].Approvals) != 1 ||
		got.Phases[0].Approvals[0].Subject != "bo" ||
		got.Phases[0].Operation != "" {
		t.Fatalf("stored approval wait: %v", err)
	}
}

func checkDefaultConflicts(
	t *testing.T,
	store defaultStore,
	queued *job.Job,
	g *job.Gate,
	f fixture,
) {
	t.Helper()
	e := entry(f.unit, job.ActionUnitRunApply)
	e.JobID, e.ObjectID, e.Reason = string(queued.ID), f.unit.UnitID(), job.ReasonApprovalDefault
	for _, tc := range []struct {
		name string
		edit func(*job.Job, *job.Gate)
		want error
	}{
		{"version", func(x *job.Job, _ *job.Gate) { x.Version++ }, job.ErrConflict},
		{"starter", func(x *job.Job, _ *job.Gate) { x.StartedBy = recheckOther }, job.ErrConflict},
		{"phase", func(x *job.Job, _ *job.Gate) { x.Current++ }, job.ErrConflict},
		{"namespace", func(x *job.Job, _ *job.Gate) { x.NamespaceID = recheckOther }, job.ErrConflict},
		{"no increase", func(_ *job.Job, a *job.Gate) { a.Approvals = 1 }, job.ErrInvalid},
		{"malformed", func(_ *job.Job, a *job.Gate) { a.Approvals = -1 }, job.ErrInvalid},
		{"owner", func(_ *job.Job, a *job.Gate) {
			a.Name = recheckScoped
			a.UnitOwners = true
			a.Scope = gate.NamespaceScope(recheckOther)
		}, job.ErrInvalid},
		{"foreign", func(_ *job.Job, a *job.Gate) {
			a.Name = "default/namespace/other"
			a.UnitOwners = true
			a.Scope = gate.NamespaceScope(recheckOther)
		}, job.ErrInvalid},
		{"missing IDs", func(_ *job.Job, a *job.Gate) {
			a.Name = recheckScoped
			a.Users = []string{"bo"}
		}, job.ErrInvalid},
	} {
		x, a := *queued, *g
		tc.edit(&x, &a)
		if err := store.RequireDefaults(t.Context(), &x, []job.Gate{a}, f.fence, e); !errors.Is(err, tc.want) {
			t.Fatalf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}
	checkDefaultEntries(t, store, queued, g, f)
}

// checkDefaultEntries sends an audit entry that does not describe the
// queued job directly to the store. The store refuses it with no change.
func checkDefaultEntries(t *testing.T, store defaultStore, queued *job.Job, g *job.Gate, f fixture) {
	t.Helper()
	e := entry(f.unit, job.ActionUnitRunApply)
	e.JobID, e.ObjectID, e.Reason = string(queued.ID), f.unit.UnitID(), job.ReasonApprovalDefault
	for _, tc := range []struct {
		name string
		edit func(*audit.Entry)
	}{
		{"job", func(x *audit.Entry) { x.JobID = recheckOther }},
		{"object", func(x *audit.Entry) { x.Object = recheckOther }},
		{"object ID", func(x *audit.Entry) { x.ObjectID = recheckOther }},
		{"denied", func(x *audit.Entry) { x.Outcome = audit.OutcomeDenied }},
		{"no reason", func(x *audit.Entry) { x.Reason = "" }},
	} {
		x := e
		tc.edit(&x)
		err := store.RequireDefaults(t.Context(), queued, []job.Gate{*g}, f.fence, x)
		if !errors.Is(err, job.ErrInvalid) {
			t.Fatalf("entry %s: got %v, want %v", tc.name, err, job.ErrInvalid)
		}
	}
	if err := store.RequireDefaults(t.Context(), nil, []job.Gate{*g}, f.fence, e); !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("no job: got %v, want %v", err, job.ErrInvalid)
	}
}

func testQueuedDefaults(t *testing.T, h Harness) {
	t.Helper()
	f := setUp(t, h)
	q := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)
	var d job.Decision
	readErr := context.Canceled
	cfg := job.ReconcilerConfig{
		Reviews:         nil,
		Store:           h.Jobs,
		QueueTimeout:    0,
		DispatchTimeout: 0,
		StateTimeout:    0,
		MaxPlanAge:      0,
		Approvers:       approverPolicy(),
		FreshGuard:      freshstep.Guard{},
		Batch:           0,
		Log:             nil,
		Namespaces:      h.Namespaces,
		Principal:       HousekeepingPrincipal(t, "job-reconcile"),
		Authorizer:      AllowAll{},
		Now:             func() time.Time { return q.CreatedAt },
		Recheck:         func(context.Context, *job.Job) (job.Decision, error) { return d, readErr },
		DecidePlan:      nil,
	}
	r, err := job.NewReconciler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var want job.ReconcileResult
	want.Waiting = 1
	checkDefaultRun(t, r, want)
	checkDefaultHeld(t, h, &q)
	checkDefaultDenial(t, h, f, q.ID)
	readErr = nil
	g := standardApprovalGates()[0]
	g.Name, g.BindPlan = recheckName, false
	d.Allow = true
	d.Gates = map[job.PhaseKind][]job.Gate{job.PhaseApply: {g}}
	want.Waiting, want.Gated = 0, 1
	checkDefaultRun(t, r, want)
	d.Gates = nil
	want.Gated = 0
	checkDefaultRun(t, r, want)
	assertState(t, h, q.ID, job.StateAwaitingApproval)
	if got, err := h.Jobs.Get(t.Context(), q.ID); err != nil || got.Wait != job.WaitNone {
		t.Fatalf("wait after the approval default = %q, %v; want none", got.Wait, err)
	}
	checkDefaultWaitEntry(t, h, f, q.ID)
}

// checkDefaultHeld fails t unless the job q shows the approval default wait
// after a failed read, with no gate and no dispatch.
func checkDefaultHeld(t *testing.T, h Harness, q *job.Job) {
	t.Helper()
	got, err := h.Jobs.Get(t.Context(), q.ID)
	if err != nil || got.Version != q.Version+1 || got.State != job.StateQueued ||
		got.Wait != job.WaitApprovalDefaults || len(got.Phases[0].Gates) != 0 || got.Phases[0].Operation != "" {
		t.Fatalf("after a failed read: version %d, state %s, wait %q, %v; want queued with %q", got.Version,
			got.State, got.Wait, err, job.WaitApprovalDefaults)
	}
}

func checkDefaultDenial(t *testing.T, h Harness, f fixture, id job.ID) {
	t.Helper()
	entries, err := h.Domain.AuditEntries(t.Context(), f.fence.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for i := range entries {
		e := &entries[i]
		if e.JobID != string(id) {
			continue
		}
		count++
		if e.Outcome != audit.OutcomeDenied || e.Namespace != f.fence.Namespace || e.Object != f.unit.String() ||
			e.ObjectID != f.unit.UnitID() || e.Action != string(identity.ActionJobReconcile) ||
			e.Reason != job.ReconcileName+": cannot verify the approval defaults" {
			t.Fatal("wrong denial")
		}
	}
	if count != 1 {
		t.Fatalf("denials = %d, want one", count)
	}
}

func testDefaultFence(t *testing.T, h Harness) {
	t.Helper()
	testDefaultRefusal(t, h, namespace.ErrFenced)
}

func testDefaultClaim(t *testing.T, h Harness) {
	t.Helper()
	testDefaultRefusal(t, h, job.ErrInvalid)
}

func testDefaultAuditFailure(t *testing.T, h Harness) {
	t.Helper()
	if h.FailAudit != nil {
		testDefaultRefusal(t, h, errDefaultAudit)
	}
}

func testDefaultRefusal(t *testing.T, h Harness, want error) {
	t.Helper()
	f := setUp(t, h)
	j := newJob(f.unit, job.OperationRefresh, "")
	if errors.Is(want, job.ErrInvalid) {
		j.Phases[0].Claims = 1
	}
	made := create(t, h, f, j, nil)
	q, err := h.Jobs.Get(t.Context(), made.ID)
	if err != nil {
		t.Fatal(err)
	}
	if errors.Is(want, namespace.ErrFenced) {
		if _, err = h.Domain.BumpFence(t.Context(), f.fence); err != nil {
			t.Fatal(err)
		}
	}
	if errors.Is(want, errDefaultAudit) {
		h.FailAudit(t)
	}
	e := entry(f.unit, job.ActionUnitRunApply)
	e.JobID, e.ObjectID, e.Reason = string(q.ID), f.unit.UnitID(), job.ReasonApprovalDefault
	gs := standardApprovalGates()
	gs[0].Name, gs[0].BindPlan = recheckName, false
	store, ok := h.Jobs.(defaultStore)
	if !ok {
		t.Fatal("missing default store")
	}
	err = store.RequireDefaults(t.Context(), &q, gs, f.fence, e)
	if err == nil || !errors.Is(want, errDefaultAudit) && !errors.Is(err, want) {
		t.Fatalf("RequireDefaults = %v, want refusal %v", err, want)
	}
	checkDefaultUnchanged(t, h, &q)
	checkNoDefaultEntry(t, h, f, q.ID)
}

func checkNoDefaultEntry(t *testing.T, h Harness, f fixture, id job.ID) {
	t.Helper()
	entries, err := h.Domain.AuditEntries(t.Context(), f.fence.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	for i := range entries {
		if entries[i].JobID == string(id) {
			t.Fatal("unexpected success entry")
		}
	}
}

var errDefaultAudit = errors.New("audit failure")

func checkDefaultUnchanged(t *testing.T, h Harness, q *job.Job) {
	t.Helper()
	got, err := h.Jobs.Get(t.Context(), q.ID)
	if err != nil || got.Version != q.Version || got.State != job.StateQueued || len(got.Phases[0].Gates) != 0 ||
		got.Phases[0].Operation != "" {
		t.Fatalf("changed after refusal: %v", err)
	}
}

func checkDefaultRun(t *testing.T, r *job.Reconciler, want job.ReconcileResult) {
	t.Helper()
	if res, err := r.Reconcile(t.Context()); err != nil || res != want {
		t.Fatalf("recheck: %+v %v, want %+v", res, err, want)
	}
}

func checkDefaultWaitEntry(t *testing.T, h Harness, f fixture, id job.ID) {
	t.Helper()
	const denialAndWait = 2
	if n := reconcileEntries(t, h, f, id); n != denialAndWait {
		t.Fatalf("entries = %d, want 2", n)
	}
	entries, err := h.Domain.AuditEntries(t.Context(), f.fence.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	for i := range entries {
		e := &entries[i]
		if e.JobID == string(id) && e.Outcome == audit.OutcomeSuccess && e.ObjectID == f.unit.UnitID() &&
			e.Namespace == f.fence.Namespace && e.Reason == job.ReconcileName+": the approval default added a requirement" {
			return
		}
	}
	t.Fatal("missing approval wait entry")
}
