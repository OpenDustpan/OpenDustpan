package jobtest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// planStore holds the writes of the decision of a stored plan that the suite
// requires from each adapter.
type planStore interface {
	DecidePlan(ctx context.Context, expected *job.Job, d job.PlanDecision, fence namespace.Fence, e audit.Entry) error
	HoldPlan(ctx context.Context, expected *job.Job, h job.PlanHolder, fence namespace.Fence, e audit.Entry) error
	StartPlan(ctx context.Context, expected *job.Job, start job.PlanStart, fence namespace.Fence, e audit.Entry) error
}

// planDecisionCases returns the cases of the decision of a stored plan.
func planDecisionCases() []suiteCase {
	return []suiteCase{
		{"an apply starts only with an allowing decision for its plan", testDispatchNeedsDecision},
		{"a plan decision is stored one time with its entry", testDecidePlan},
		{"a plan decision that is not valid is refused", testDecidePlanInvalid},
		{"a plan decision refuses a stale or moved job", testDecidePlanConflicts},
		{"a plan decision refuses a stale fence", testDecidePlanFence},
		{"a plan decision rolls back if the audit fails", testDecidePlanAuditFailure},
		{"a new plan phase drops the plan decision", testReplanDropsDecision},
		{"a hold shows the wait for the plan gates", testHoldPlan},
		{"the reconcile asks the gates one time before the approval wait", testReconcileDecides},
		{"the reconcile ends a job whose plan a gate denied", testReconcileDenied},
		{"the reconcile holds an apply that no gate decided", testReconcileUndecided},
		{"the reconcile ends a job whose unit is gone at the gates", testReconcileGatesUnitGone},
		{"a plan decision and a hold refuse a unit that is gone", testPlanWritesUnitGone},
		{"a plan decision and a hold refuse a stale plan", testPlanWritesStale},
		{"the reconcile plans again before the gates decide a stale plan", testReconcileStaleBeforeGates},
		{"the reconcile asks no gate and holds nothing without its action", testReconcileGatesDenied},
		{"a claim ends an apply phase that no gate decided", testClaimEndsUndecided},
		{"a new decision replaces one that decides nothing", testReplaceInvalidDecision},
		{"the gates get a plan with a warn, open approvals or an error once", testReconcileHeldDecision},
		{"a new cause of the wait gets one entry", testReconcileHoldNewCause},
		{"a person starts the apply after a warn, and a new plan drops the start", testStartPlan},
		{"the store refuses a start that does not answer the warn", testStartPlanInvalid},
		{"a start with a key keeps its answer", testStartPlanKeepsTheAnswer},
		{"a start that changes nothing keeps no answer", testStartPlanKeepsNoAnswer},
		{"a start after a warn of a unit that is gone", testStartPlanUnitGone},
		{"a start by a dev subject starts nothing on a production installation", testStartPlanDevSubject},
		{"the reconcile records the refusal when it cannot show the wait", testReconcileHoldFails},
	}
}

// decisionFor returns a decision with the result for the plan of the apply
// phase that j waits for.
func decisionFor(j *job.Job, result gate.Result) job.PlanDecision {
	return job.PlanDecision{
		Record: gate.NewRecordID(),
		Result: result,
		Plan:   j.Phases[j.Current-1].Plan.Binding(),
		At:     time.Time{},
		Start:  nil,
	}
}

// planGates decides the stored plan of a queued job, as the field DecidePlan of
// job.ReconcilerConfig does.
type planGates = func(ctx context.Context, j *job.Job, fence namespace.Fence) (job.PlanDecision, error)

// gatesWith returns gates that give each plan the result.
func gatesWith(result gate.Result) planGates {
	return func(_ context.Context, j *job.Job, _ namespace.Fence) (job.PlanDecision, error) {
		return decisionFor(j, result), nil
	}
}

// gatesFail returns gates that decide no plan and return err.
func gatesFail(err error) planGates {
	return func(context.Context, *job.Job, namespace.Fence) (job.PlanDecision, error) {
		var none job.PlanDecision

		return none, err
	}
}

// undecided stores an apply job that waits to dispatch its apply phase, and
// whose plan the gates did not decide.
func undecided(t *testing.T, h Harness, f fixture) job.Job {
	t.Helper()

	j := plannedAt(f.unit, job.OperationApply, "", time.Now())
	j.Phases[1].Decision = nil

	return storedJob(t, h, f, j)
}

// storedJob creates j and returns it as the store reads it.
func storedJob(t *testing.T, h Harness, f fixture, j *job.Job) job.Job {
	t.Helper()

	made := create(t, h, f, j, nil)

	got, err := h.Jobs.Get(t.Context(), made.ID)
	if err != nil {
		t.Fatal(err)
	}

	return got
}

// planRig is a queued job with a plan that no gate decided.
type planRig struct {
	f     fixture
	store planStore
	q     job.Job
	e     audit.Entry
}

func planFixture(t *testing.T, h Harness) planRig {
	t.Helper()

	f := setUp(t, h)

	store, ok := h.Jobs.(planStore)
	if !ok {
		t.Fatal("the job store keeps no plan decision")
	}

	q := undecided(t, h, f)
	e := entry(f.unit, identity.ActionJobReconcile)
	e.JobID, e.ObjectID = string(q.ID), f.unit.UnitID()
	e.Reason = job.ReconcileName + ": the gates decided the plan"

	return planRig{f: f, store: store, q: q, e: e}
}

// allowPlan stores an allowing decision for the plan that j waits with, as the
// reconcile does, and returns the job after it.
func allowPlan(t *testing.T, h Harness, f fixture, j *job.Job) job.Job {
	t.Helper()

	store, ok := h.Jobs.(planStore)
	if !ok {
		t.Fatal("the job store keeps no plan decision")
	}

	e := entry(f.unit, identity.ActionJobReconcile)
	e.JobID, e.ObjectID = string(j.ID), f.unit.UnitID()
	e.Reason = job.ReconcileName + ": the gates decided the plan"

	if err := store.DecidePlan(t.Context(), j, decisionFor(j, gate.ResultAllow), f.fence, e); err != nil {
		t.Fatalf("DecidePlan = %v", err)
	}

	return jobOf(t, h, j.ID)
}

func testDispatchNeedsDecision(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for _, tc := range []struct {
		name   string
		result gate.Result
		edit   func(*job.PlanDecision)
		want   error
	}{
		{"no decision", "", nil, job.ErrPlanUndecided},
		{"deny", gate.ResultDeny, func(*job.PlanDecision) {}, job.ErrPlanDenied},
		{"another plan", gate.ResultAllow, func(d *job.PlanDecision) { d.Plan.Plan = "pln-other" }, job.ErrPlanUndecided},
		{"another hash", gate.ResultAllow, func(d *job.PlanDecision) { d.Plan.ApplySHA256 = "a2" }, job.ErrPlanUndecided},
		{"no plan", gate.ResultAllow, func(d *job.PlanDecision) { d.Plan.Plan = "" }, job.ErrPlanUndecided},
		{"open approvals", gate.ResultAwaitingApproval, func(*job.PlanDecision) {}, job.ErrPlanHeld},
		{"error", gate.ResultError, func(*job.PlanDecision) {}, job.ErrPlanHeld},
		{"unknown result", "ALLOW", func(*job.PlanDecision) {}, job.ErrPlanUndecided},
		{"no record", gate.ResultAllow, func(d *job.PlanDecision) { d.Record = "" }, job.ErrPlanUndecided},
		{"warn", gate.ResultWarn, func(*job.PlanDecision) {}, job.ErrPlanHeld},
		{"allow", gate.ResultAllow, func(*job.PlanDecision) {}, nil},
	} {
		j := plannedAt(f.unit, job.OperationApply, "", time.Now())
		j.Phases[1].Decision = nil

		if tc.edit != nil {
			d := decisionFor(j, tc.result)
			tc.edit(&d)
			j.Phases[1].Decision = &d
		}

		q := create(t, h, f, j, nil)

		_, err := h.Jobs.Apply(t.Context(), dispatch(&q), f.fence, nil)
		if !errors.Is(err, tc.want) {
			t.Fatalf("%s: dispatch = %v, want %v", tc.name, err, tc.want)
		}

		want := job.StateQueued
		if tc.want == nil {
			want = job.StateDispatched
		}

		assertState(t, h, q.ID, want)
	}
}

func testDecidePlan(t *testing.T, h Harness) {
	t.Helper()

	x := planFixture(t, h)
	d := decisionFor(&x.q, gate.ResultAllow)

	if err := x.store.DecidePlan(t.Context(), &x.q, d, x.f.fence, x.e); err != nil {
		t.Fatalf("DecidePlan = %v", err)
	}

	got, err := h.Jobs.Get(t.Context(), x.q.ID)
	if err != nil || got.State != job.StateQueued || got.Version != x.q.Version+1 {
		t.Fatalf("job = %s, version %d, %v; want queued, version %d", got.State, got.Version, err, x.q.Version+1)
	}

	have := got.Phases[1].Decision
	if have == nil || have.Record != d.Record || have.Result != d.Result || have.Plan != d.Plan || have.At.IsZero() {
		t.Fatalf("decision = %+v, want %+v with a time", have, d)
	}

	// A second decision never replaces the first one, also with a current copy.
	deny := decisionFor(&got, gate.ResultDeny)
	x.e.Outcome = audit.OutcomeDenied

	if err := x.store.DecidePlan(t.Context(), &got, deny, x.f.fence, x.e); !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("second decision = %v, want ErrInvalid", err)
	}

	checkHoldDenials(t, h, x.f, x.q.ID, 0)

	if after := apply(t, h, x.f, dispatch(&got)); after.State != job.StateDispatched {
		t.Fatalf("dispatch = %s, want dispatched", after.State)
	}
}

func testDecidePlanInvalid(t *testing.T, h Harness) {
	t.Helper()

	x := planFixture(t, h)

	for _, tc := range []struct {
		name string
		edit func(*job.PlanDecision, *audit.Entry)
	}{
		{"another plan", func(d *job.PlanDecision, _ *audit.Entry) { d.Plan.DisplaySHA256 = "d2" }},
		{"no record", func(d *job.PlanDecision, _ *audit.Entry) { d.Record = "" }},
		{"hostile record", func(d *job.PlanDecision, _ *audit.Entry) { d.Record = "gdr-a\nb" }},
		{"unknown result", func(d *job.PlanDecision, _ *audit.Entry) { d.Result = "maybe" }},
		{"deny with a success entry", func(d *job.PlanDecision, _ *audit.Entry) { d.Result = gate.ResultDeny }},
		{"allow with a denied entry", func(_ *job.PlanDecision, e *audit.Entry) { e.Outcome = audit.OutcomeDenied }},
		{"entry of another job", func(_ *job.PlanDecision, e *audit.Entry) { e.JobID = recheckOther }},
		{"entry of another object", func(_ *job.PlanDecision, e *audit.Entry) { e.Object = recheckOther }},
		{"entry with no reason", func(_ *job.PlanDecision, e *audit.Entry) { e.Reason = "" }},
	} {
		d, e := decisionFor(&x.q, gate.ResultAllow), x.e
		tc.edit(&d, &e)

		if err := x.store.DecidePlan(t.Context(), &x.q, d, x.f.fence, e); !errors.Is(err, job.ErrInvalid) {
			t.Fatalf("%s: DecidePlan = %v, want ErrInvalid", tc.name, err)
		}
	}

	checkHoldUnchanged(t, h, &x.q)

	// A plan phase waits for no decision.
	first := storedJob(t, h, x.f, newJob(x.f.unit, job.OperationPlan, ""))
	x.e.JobID = string(first.ID)

	err := x.store.DecidePlan(t.Context(), &first, decisionFor(&x.q, gate.ResultAllow), x.f.fence, x.e)
	if !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("plan job: DecidePlan = %v, want ErrInvalid", err)
	}
}

func testDecidePlanConflicts(t *testing.T, h Harness) {
	t.Helper()

	x := planFixture(t, h)
	d := decisionFor(&x.q, gate.ResultAllow)

	stale := x.q
	stale.Version++

	if err := x.store.DecidePlan(t.Context(), &stale, d, x.f.fence, x.e); !errors.Is(err, job.ErrConflict) {
		t.Fatalf("stale job = %v, want ErrConflict", err)
	}

	unknown, e := x.q, x.e
	unknown.ID, e.JobID = recheckOther, recheckOther

	if err := x.store.DecidePlan(t.Context(), &unknown, d, x.f.fence, e); !errors.Is(err, job.ErrNotFound) {
		t.Fatalf("unknown job = %v, want ErrNotFound", err)
	}

	moved := apply(t, h, x.f, change(&x.q, job.EventNeedApproval))

	if err := x.store.DecidePlan(t.Context(), &moved, d, x.f.fence, x.e); !errors.Is(err, job.ErrConflict) {
		t.Fatalf("job in the approval wait = %v, want ErrConflict", err)
	}
}

func testDecidePlanFence(t *testing.T, h Harness) {
	t.Helper()

	x := planFixture(t, h)

	if _, err := h.Domain.BumpFence(t.Context(), x.f.fence); err != nil {
		t.Fatal(err)
	}

	err := x.store.DecidePlan(t.Context(), &x.q, decisionFor(&x.q, gate.ResultAllow), x.f.fence, x.e)
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("stale fence = %v, want ErrFenced", err)
	}

	checkHoldUnchanged(t, h, &x.q)
}

func testDecidePlanAuditFailure(t *testing.T, h Harness) {
	t.Helper()

	if h.FailAudit == nil {
		return
	}

	x := planFixture(t, h)

	h.FailAudit(t)

	err := x.store.DecidePlan(t.Context(), &x.q, decisionFor(&x.q, gate.ResultAllow), x.f.fence, x.e)
	if err == nil {
		t.Fatal("DecidePlan with a failed audit = nil, want an error")
	}

	checkHoldUnchanged(t, h, &x.q)
}

func testReplanDropsDecision(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := planned(t, h, f, "", time.Now())

	if j.Phases[1].Decision == nil {
		t.Fatal("the planned job has no decision")
	}

	if back := apply(t, h, f, change(&j, job.EventReplan)); back.Phases[1].Decision != nil {
		t.Fatalf("decision after the replan = %+v, want none", back.Phases[1].Decision)
	}
}

func testHoldPlan(t *testing.T, h Harness) {
	t.Helper()

	x := planFixture(t, h)

	if err := x.store.HoldPlan(t.Context(), &x.q, job.PlanHolderNone, x.f.fence, x.e); !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("HoldPlan with a success entry = %v, want ErrInvalid", err)
	}

	x.e.Outcome = audit.OutcomeDenied

	if err := x.store.HoldPlan(t.Context(), &x.q, "runner", x.f.fence, x.e); !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("unknown holder = %v, want ErrInvalid", err)
	}

	if err := x.store.HoldPlan(t.Context(), &x.q, job.PlanHolderNone, x.f.fence, x.e); err != nil {
		t.Fatalf("HoldPlan = %v", err)
	}

	checkPlanWait(t, h, x.q.ID, job.WaitPlanGates)
	checkHoldDenials(t, h, x.f, x.q.ID, 1)

	// The decision ends the wait.
	held, err := h.Jobs.Get(t.Context(), x.q.ID)
	if err != nil {
		t.Fatal(err)
	}

	x.e.Outcome = audit.OutcomeSuccess

	err = x.store.DecidePlan(t.Context(), &held, decisionFor(&held, gate.ResultAllow), x.f.fence, x.e)
	if err != nil {
		t.Fatalf("DecidePlan of a held job = %v", err)
	}

	checkPlanWait(t, h, x.q.ID, job.WaitNone)
}

func checkPlanWait(t *testing.T, h Harness, id job.ID, want job.WaitReason) {
	t.Helper()

	got, err := h.Jobs.Get(t.Context(), id)
	if err != nil || got.State != job.StateQueued || got.Wait != want {
		t.Fatalf("job = %s, wait %q, %v; want queued, wait %q", got.State, got.Wait, err, want)
	}
}

// reconcilePlans runs one reconcile of h with gates.
func reconcilePlans(t *testing.T, h Harness, gates planGates) job.ReconcileResult {
	t.Helper()

	return reconcilePlansAhead(t, h, gates, 0)
}

// planRetry is a time after which the reconcile asks the gates again for a plan
// whose last evaluation ended in an error.
const planRetry = 11 * time.Minute

// reconcilePlansAhead runs one reconcile with a clock that is ahead of the store.
func reconcilePlansAhead(t *testing.T, h Harness, gates planGates, ahead time.Duration) job.ReconcileResult {
	t.Helper()

	cfg := reconcilerConfig(t, h, h.Jobs)
	cfg.DecidePlan = gates
	cfg.Now = func() time.Time { return time.Now().Add(ahead) }

	r, err := job.NewReconciler(cfg)
	if err != nil {
		t.Fatal(err)
	}

	res, err := r.Reconcile(t.Context())
	if err != nil {
		t.Fatalf("Reconcile = %v", err)
	}

	return res
}

func testReconcileDecides(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := plannedAt(f.unit, job.OperationApply, "", time.Now())
	j.Phases[1].Decision = nil
	j.Phases[1].Gates = standardApprovalGates()
	q := create(t, h, f, j, nil)

	type question struct {
		job   job.ID
		plan  job.PlanBinding
		fence namespace.Fence
	}

	var asked []question

	gates := func(_ context.Context, j *job.Job, fence namespace.Fence) (job.PlanDecision, error) {
		asked = append(asked, question{job: j.ID, plan: j.Phases[j.Current-1].Plan.Binding(), fence: fence})

		return decisionFor(j, gate.ResultAllow), nil
	}

	if res := reconcilePlans(t, h, gates); res.Gated != 1 {
		t.Fatalf("reconcile = %+v, want one job in the approval wait", res)
	}

	got, err := h.Jobs.Get(t.Context(), q.ID)
	if err != nil || got.State != job.StateAwaitingApproval || got.Phases[1].Decision == nil {
		t.Fatalf("job = %s, decision %+v, %v; want awaiting-approval with a decision", got.State,
			got.Phases[1].Decision, err)
	}

	reconcilePlans(t, h, gates)

	want := []question{{job: q.ID, plan: q.Phases[0].Plan.Binding(), fence: f.fence}}
	if !slices.Equal(asked, want) {
		t.Fatalf("the gates got %+v, want one question for the plan of job %s", asked, q.ID)
	}
}

func testReconcileDenied(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := plannedAt(f.unit, job.OperationApply, "", time.Now())
	j.Phases[1].Decision = nil
	j.Phases[1].Gates = standardApprovalGates()
	q := create(t, h, f, j, nil)

	res := reconcilePlans(t, h, gatesWith(gate.ResultDeny))
	if res.Ended != 1 || res.Gated != 0 || res.Dispatched != 0 {
		t.Fatalf("reconcile = %+v, want one ended job and no approval wait", res)
	}

	got, err := h.Jobs.Get(t.Context(), q.ID)
	if err != nil || got.State != job.StateFailed || got.Phases[1].Decision == nil ||
		!strings.Contains(got.Reason, string(got.Phases[1].Decision.Record)) {
		t.Fatalf("job = %s, reason %q, %v; want failed with the decision record in the reason", got.State, got.Reason,
			err)
	}

	checkHoldDenials(t, h, f, q.ID, 1)
}

func testReconcileUndecided(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	q := undecided(t, h, f)

	otherPlan := func(_ context.Context, j *job.Job, _ namespace.Fence) (job.PlanDecision, error) {
		d := decisionFor(j, gate.ResultAllow)
		d.Plan.Plan = "pln-other"

		return d, nil
	}

	for i, gates := range []planGates{
		nil, gatesFail(context.DeadlineExceeded), gatesWith("maybe"), otherPlan,
	} {
		if res := reconcilePlans(t, h, gates); res.Waiting != 1 || res.Dispatched != 0 {
			t.Fatalf("reconcile %d = %+v, want one waiting job", i, res)
		}

		checkPlanWait(t, h, q.ID, job.WaitPlanGates)
		// The wait has one entry, also after many runs.
		checkHoldDenials(t, h, f, q.ID, 1)
	}

	if res := reconcilePlans(t, h, gatesWith(gate.ResultAllow)); res.Dispatched != 1 {
		t.Fatalf("reconcile after a decision = %+v, want one dispatch", res)
	}
}

// testReconcileHeldDecision proves that a warn, open approvals and an error keep
// the job waiting, and that the gates get such a plan one time. After an error
// they get it again, but not at the next run.
func testReconcileHeldDecision(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for _, result := range []gate.Result{gate.ResultWarn, gate.ResultAwaitingApproval, gate.ResultError} {
		q := undecided(t, h, f)
		asked := 0
		gates := func(_ context.Context, j *job.Job, _ namespace.Fence) (job.PlanDecision, error) {
			asked++

			return decisionFor(j, result), nil
		}

		for range 3 {
			if res := reconcilePlans(t, h, gates); res.Waiting != 1 || res.Dispatched != 0 {
				t.Fatalf("%s: reconcile = %+v, want one waiting job", result, res)
			}
		}

		got, err := h.Jobs.Get(t.Context(), q.ID)
		if err != nil || asked != 1 || got.Wait != job.WaitPlanGates || got.Phases[1].Decision == nil ||
			got.Phases[1].Decision.Result != result {
			t.Fatalf("%s: asked %d times, wait %q, decision %+v, %v; want one question and the stored result",
				result, asked, got.Wait, got.Phases[1].Decision, err)
		}

		// The entry of the decision is the entry of the wait too.
		checkHoldDenials(t, h, f, q.ID, 1)
		checkAskedAgain(t, h, f, q.ID, result)

		later := reconcilePlansAhead(t, h, gatesWith(gate.ResultAllow), planRetry)
		if want := result == gate.ResultError; (later.Dispatched == 1) != want {
			t.Fatalf("%s: a later reconcile = %+v, want a dispatch only after an error", result, later)
		}

		if result != gate.ResultError {
			apply(t, h, f, change(&got, job.EventCancel))
		}
	}
}

// checkAskedAgain runs the reconcile at a time before and after the next
// evaluation. Only an error is asked again, and each answer adds one entry.
func checkAskedAgain(t *testing.T, h Harness, f fixture, id job.ID, result gate.Result) {
	t.Helper()

	gates := gatesWith(result)

	want := 1

	for _, at := range []struct {
		ahead time.Duration
		asks  bool
	}{{planRetry - 2*time.Minute, false}, {-time.Hour, false}, {planRetry, true}, {planRetry, true}, {-48 * time.Hour, true}} {
		if at.asks && result == gate.ResultError {
			want++
		}

		if res := reconcilePlansAhead(t, h, gates, at.ahead); res.Waiting != 1 {
			t.Fatalf("%s, %s ahead: reconcile = %+v, want one waiting job", result, at.ahead, res)
		}

		checkHoldDenials(t, h, f, id, want)
	}
}

// testReconcileHoldNewCause proves that a job that already waits shows a cause that
// a new evaluation cannot remove, one time, and keeps it over a short fault.
func testReconcileHoldNewCause(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	q := undecided(t, h, f)

	for i, step := range []struct {
		gates   planGates
		holder  job.PlanHolder
		entries int
	}{
		{gatesWith(gate.ResultError), job.PlanHolderNone, 1},
		{gatesFail(job.ErrPlanStarter), job.PlanHolderStarter, 2},
		{gatesFail(job.ErrPlanStarter), job.PlanHolderStarter, 2},
		{gatesFail(job.ErrConflict), job.PlanHolderStarter, 2},
		{gatesFail(job.ErrPlanCredential), job.PlanHolderCredential, 3},
	} {
		reconcilePlansAhead(t, h, step.gates, planRetry)
		checkHoldDenials(t, h, f, q.ID, step.entries)

		got, err := h.Jobs.Get(t.Context(), q.ID)
		if err != nil || got.Wait != job.WaitPlanGates || got.WaitsFor != string(step.holder) {
			t.Fatalf("step %d: wait %q for %q, %v; want the holder %q", i, got.Wait, got.WaitsFor, err, step.holder)
		}
	}
}

// warned returns x with a warn as the decision of its job, and the success entry
// and the start of a person that answer it.
// warnStarter is the person who starts an apply after a warn.
const warnStarter = "carol"

func warned(t *testing.T, h Harness, x *planRig) job.PlanStart {
	t.Helper()

	deny := x.e
	deny.Outcome = audit.OutcomeDenied

	if err := x.store.DecidePlan(t.Context(), &x.q, decisionFor(&x.q, gate.ResultWarn), x.f.fence, deny); err != nil {
		t.Fatalf("DecidePlan = %v", err)
	}

	x.q = jobOf(t, h, x.q.ID)
	x.e.Subject = warnStarter

	return job.PlanStart{
		Decision: x.q.Phases[1].Decision.Record, Subject: warnStarter, PrincipalID: "prn-carol", At: time.Time{},
	}
}

func testStartPlan(t *testing.T, h Harness) {
	t.Helper()

	x := planFixture(t, h)
	start := warned(t, h, &x)

	if x.q.Wait != job.WaitPlanGates {
		t.Fatalf("wait = %q, want %q", x.q.Wait, job.WaitPlanGates)
	}

	if err := x.store.StartPlan(t.Context(), &x.q, start, x.f.fence, x.e); err != nil {
		t.Fatalf("StartPlan = %v", err)
	}

	got := jobOf(t, h, x.q.ID)
	have := got.Phases[1].Decision.Start

	if have == nil || have.At.IsZero() || got.Wait != job.WaitNone || got.Version != x.q.Version+1 {
		t.Fatalf("start = %+v, wait %q, version %d; want a start with a time", have, got.Wait, got.Version)
	}

	start.At = have.At
	if *have != start {
		t.Fatalf("start = %+v, want %+v", *have, start)
	}

	// A second start does not replace the first person.
	start.Subject, x.e.Subject = "bo", "bo"
	if err := x.store.StartPlan(t.Context(), &got, start, x.f.fence, x.e); !errors.Is(err, job.ErrTransition) {
		t.Fatalf("second start = %v, want ErrTransition", err)
	}

	again := apply(t, h, x.f, change(&got, job.EventReplan))
	if again.Phases[1].Decision != nil {
		t.Fatalf("decision after the replan = %+v, want none", again.Phases[1].Decision)
	}

	next := undecided(t, h, x.f)
	x.q = next
	x.e.JobID = string(next.ID)
	start = warned(t, h, &x)

	if err := x.store.StartPlan(t.Context(), &x.q, start, x.f.fence, x.e); err != nil {
		t.Fatalf("StartPlan = %v", err)
	}

	got = jobOf(t, h, next.ID)
	if after := apply(t, h, x.f, dispatch(&got)); after.State != job.StateDispatched {
		t.Fatalf("dispatch = %s, want dispatched", after.State)
	}
}

func testStartPlanInvalid(t *testing.T, h Harness) {
	t.Helper()

	x := planFixture(t, h)
	start := warned(t, h, &x)

	for _, tc := range []struct {
		name string
		edit func(*job.PlanStart, *audit.Entry, *job.Job)
		want error
	}{
		{
			"another decision", func(s *job.PlanStart, _ *audit.Entry, _ *job.Job) { s.Decision = gate.NewRecordID() },
			job.ErrPlanChanged,
		},
		{
			"no person", func(s *job.PlanStart, e *audit.Entry, _ *job.Job) { s.Subject, e.Subject = "", "" },
			job.ErrInvalid,
		},
		{"no ID", func(s *job.PlanStart, _ *audit.Entry, _ *job.Job) { s.PrincipalID = "" }, job.ErrInvalid},
		{
			"entry of another person", func(_ *job.PlanStart, e *audit.Entry, _ *job.Job) { e.Subject = "bo" },
			job.ErrInvalid,
		},
		{
			"denied entry", func(_ *job.PlanStart, e *audit.Entry, _ *job.Job) { e.Outcome = audit.OutcomeDenied },
			job.ErrInvalid,
		},
		{"entry with no reason", func(_ *job.PlanStart, e *audit.Entry, _ *job.Job) { e.Reason = "" }, job.ErrInvalid},
		{"old copy", func(_ *job.PlanStart, _ *audit.Entry, q *job.Job) { q.Version-- }, job.ErrConflict},
	} {
		s, e, q := start, x.e, x.q
		tc.edit(&s, &e, &q)

		if err := x.store.StartPlan(t.Context(), &q, s, x.f.fence, e); !errors.Is(err, tc.want) {
			t.Fatalf("%s: StartPlan = %v, want %v", tc.name, err, tc.want)
		}
	}

	checkHoldUnchanged(t, h, &x.q)

	// The gates give no start with a decision.
	fresh := undecided(t, h, x.f)
	d := decisionFor(&fresh, gate.ResultWarn)
	start.Decision, start.At = d.Record, time.Now()
	d.Start = &start
	x.e.JobID, x.e.Outcome = string(fresh.ID), audit.OutcomeDenied

	if err := x.store.DecidePlan(t.Context(), &fresh, d, x.f.fence, x.e); !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("decision with a start = %v, want ErrInvalid", err)
	}
}

// testStartPlanDevSubject proves that the start of a restored backup of a dev
// installation has no effect on production. The same start counts on a dev one.
func testStartPlanDevSubject(t *testing.T, h Harness) {
	t.Helper()

	x := planFixture(t, h)
	start := warned(t, h, &x)

	if err := x.store.StartPlan(t.Context(), &x.q, start, x.f.fence, x.e); err != nil {
		t.Fatalf("StartPlan = %v", err)
	}

	for _, tc := range []struct {
		policy gate.ApproverPolicy
		state  job.State
		wait   job.WaitReason
	}{
		{gate.ApproverPolicy{Production: true, IsDev: nil}, job.StateQueued, job.WaitPlanGates},
		{
			gate.ApproverPolicy{Production: true, IsDev: func(s string) bool { return s == start.Subject }},
			job.StateQueued, job.WaitPlanGates,
		},
		{gate.ApproverPolicy{Production: false, IsDev: nil}, job.StateDispatched, job.WaitNone},
	} {
		cfg := reconcilerConfig(t, h, h.Jobs)
		cfg.Approvers = tc.policy

		r, err := job.NewReconciler(cfg)
		if err != nil {
			t.Fatal(err)
		}

		if _, err = r.Reconcile(t.Context()); err != nil {
			t.Fatalf("Reconcile = %v", err)
		}

		if got := jobOf(t, h, x.q.ID); got.State != tc.state || got.Wait != tc.wait {
			t.Fatalf("production %v: job = %s, wait %q; want %s, wait %q",
				tc.policy.Production, got.State, got.Wait, tc.state, tc.wait)
		}
	}
}

func testStartPlanUnitGone(t *testing.T, h Harness) {
	t.Helper()

	x := planFixture(t, h)
	start := warned(t, h, &x)

	if err := h.Domain.RemoveUnit(t.Context(), x.f.fence, x.f.unit); err != nil {
		t.Fatal(err)
	}

	if err := x.store.StartPlan(t.Context(), &x.q, start, x.f.fence, x.e); !errors.Is(err, job.ErrUnitGone) {
		t.Fatalf("StartPlan = %v, want ErrUnitGone", err)
	}
}

func testReconcileGatesUnitGone(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	q := undecided(t, h, f)

	gone := gatesFail(job.ErrUnitGone)
	if res := reconcilePlans(t, h, gone); res.Ended != 1 {
		t.Fatalf("reconcile = %+v, want one ended job", res)
	}

	got, err := h.Jobs.Get(t.Context(), q.ID)
	if err != nil || got.State != job.StateFailed || got.Reason != job.ReasonUnitGone {
		t.Fatalf("job = %s, reason %q, %v; want failed, the unit is gone", got.State, got.Reason, err)
	}
}

func testPlanWritesUnitGone(t *testing.T, h Harness) {
	t.Helper()

	x := planFixture(t, h)
	if err := h.Domain.RemoveUnit(t.Context(), x.f.fence, x.f.unit); err != nil {
		t.Fatal(err)
	}

	checkPlanWrites(t, h, &x, job.ErrUnitGone)

	// With no gates the job ends too, and it does not wait.
	if res := reconcilePlans(t, h, nil); res.Ended != 1 || res.Waiting != 0 {
		t.Fatalf("reconcile = %+v, want one ended job", res)
	}
}

func testPlanWritesStale(t *testing.T, h Harness) {
	t.Helper()

	x := planFixture(t, h)
	x.q = redactedPlan(t, h, x.f)
	x.e.JobID = string(x.q.ID)

	checkPlanWrites(t, h, &x, job.ErrPlanStale)
}

// redactedPlan stores a job that waits for the decision of a plan that was
// redacted, so the plan is stale.
func redactedPlan(t *testing.T, h Harness, f fixture) job.Job {
	t.Helper()

	j := plannedAt(f.unit, job.OperationApply, "", time.Now())
	j.Phases[0].Plan.RedactedAt = time.Now()
	j.Phases[1].Decision = nil

	return storedJob(t, h, f, j)
}

// checkPlanWrites fails t unless each write of the plan of x returns want and
// changes nothing.
func checkPlanWrites(t *testing.T, h Harness, x *planRig, want error) {
	t.Helper()

	err := x.store.DecidePlan(t.Context(), &x.q, decisionFor(&x.q, gate.ResultAllow), x.f.fence, x.e)
	if !errors.Is(err, want) {
		t.Fatalf("DecidePlan = %v, want %v", err, want)
	}

	hold := x.e
	hold.Outcome = audit.OutcomeDenied

	if err := x.store.HoldPlan(t.Context(), &x.q, job.PlanHolderNone, x.f.fence, hold); !errors.Is(err, want) {
		t.Fatalf("HoldPlan = %v, want %v", err, want)
	}

	checkHoldUnchanged(t, h, &x.q)
}

func testReconcileStaleBeforeGates(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	// A deny of a stale plan does not end the job: the job plans again.
	for name, gates := range map[string]planGates{"no gates": nil, "deny": gatesWith(gate.ResultDeny)} {
		q := redactedPlan(t, h, f)

		if res := reconcilePlans(t, h, gates); res.Replanned != 1 || res.Ended != 0 {
			t.Fatalf("%s: reconcile = %+v, want one replan", name, res)
		}

		got, err := h.Jobs.Get(t.Context(), q.ID)
		if err != nil || got.State != job.StateQueued || got.Current != 0 {
			t.Fatalf("%s: job = %s at phase %d, %v; want queued at the plan phase", name, got.State, got.Current, err)
		}

		apply(t, h, f, change(&got, job.EventCancel))
	}
}

func testReconcileGatesDenied(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	q := undecided(t, h, f)
	asked := false

	for _, gates := range []planGates{nil, func(
		_ context.Context, j *job.Job, _ namespace.Fence,
	) (job.PlanDecision, error) {
		asked = true

		return decisionFor(j, gate.ResultAllow), nil
	}} {
		cfg := reconcilerConfig(t, h, h.Jobs)
		cfg.DecidePlan = gates
		cfg.Authorizer = denyReconciles{AllowAll: AllowAll{}}

		r, err := job.NewReconciler(cfg)
		if err != nil {
			t.Fatal(err)
		}

		if res, err := r.Reconcile(t.Context()); err != nil || res.Failed != 1 {
			t.Fatalf("Reconcile = %+v, %v; want one failed job", res, err)
		}
	}

	if asked {
		t.Fatal("the reconcile asked the gates without its action")
	}

	checkHoldUnchanged(t, h, &q)
}

// denyReconciles is an authorizer that denies each action.
type denyReconciles struct{ AllowAll }

// Authorize implements identity.Authorizer.
func (denyReconciles) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return identity.ErrDenied
}

// changedDecision is a job store that gives each apply phase the decision that
// decide returns, as a job that another version or a restore stored.
type changedDecision struct {
	job.Store

	decide func(j *job.Job) *job.PlanDecision
}

// Get implements job.Store.
func (s changedDecision) Get(ctx context.Context, id job.ID) (job.Job, error) {
	j, err := s.Store.Get(ctx, id)
	if err == nil && job.NeedsPlanDecision(&j) {
		j.Phases[j.Current].Decision = s.decide(&j)
	}

	return j, err
}

func testClaimEndsUndecided(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for name, tc := range map[string]struct {
		decide func(j *job.Job) *job.PlanDecision
		want   error
	}{
		"no decision": {func(*job.Job) *job.PlanDecision { return nil }, job.ErrPlanUndecided},
		"a result longer than an audit reason": {func(j *job.Job) *job.PlanDecision {
			d := decisionFor(j, gate.Result(strings.Repeat("x", longResult)))

			return &d
		}, job.ErrPlanUndecided},
		"a warn": {func(j *job.Job) *job.PlanDecision {
			d := decisionFor(j, gate.ResultWarn)

			return &d
		}, job.ErrPlanHeld},
		"a deny": {func(j *job.Job) *job.PlanDecision {
			d := decisionFor(j, gate.ResultDeny)

			return &d
		}, job.ErrPlanDenied},
	} {
		j := planned(t, h, f, "", time.Now())
		apply(t, h, f, dispatch(&j))

		c := job.NewClaimer(changedDecision{Store: h.Jobs, decide: tc.decide}, h.Durable, h.Namespaces, NoGates{})

		_, err := c.Claim(t.Context(), request(runnerOne, longRenew, runnerKind(&j)))
		if !errors.Is(err, durable.ErrNoWork) {
			t.Fatalf("%s: Claim = %v, want ErrNoWork", name, err)
		}

		got, err := h.Jobs.Get(t.Context(), j.ID)
		if err != nil || got.State != job.StateFailed || !strings.Contains(got.Reason, tc.want.Error()) {
			t.Fatalf("%s: job = %s, reason %q, %v; want failed with %v", name, got.State, got.Reason, err, tc.want)
		}

		checkHoldDenials(t, h, f, j.ID, 1)
	}
}

// longResult is a length above the limit of an audit reason.
const longResult = 2000

// testReplaceInvalidDecision stores a decision that decides nothing, as another
// version can. A new decision replaces it.
func testReplaceInvalidDecision(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := plannedAt(f.unit, job.OperationApply, "", time.Now())
	d := decisionFor(j, "maybe")
	j.Phases[1].Decision = &d
	storedJob(t, h, f, j)

	if res := reconcilePlans(t, h, gatesWith(gate.ResultAllow)); res.Dispatched != 1 {
		t.Fatalf("reconcile = %+v, want one dispatch after a new decision", res)
	}
}

// noHold is a job store whose HoldPlan fails.
type noHold struct {
	job.Store
	planStore
	job.StartDenier
	job.FreezeStore
}

// HoldPlan implements the plan decision store.
func (noHold) HoldPlan(context.Context, *job.Job, job.PlanHolder, namespace.Fence, audit.Entry) error {
	return job.ErrUnitOutsideFence
}

func testReconcileHoldFails(t *testing.T, h Harness) {
	t.Helper()

	x := planFixture(t, h)

	denier, ok := h.Jobs.(job.StartDenier)
	if !ok {
		t.Fatal("the job store writes no denied entry of a start")
	}

	store := noHold{Store: h.Jobs, planStore: x.store, StartDenier: denier, FreezeStore: h.Freezes}

	r, err := job.NewReconciler(reconcilerWithNoGates(t, h, store))
	if err != nil {
		t.Fatal(err)
	}

	if res, err := r.Reconcile(t.Context()); err != nil || res.Failed != 1 || res.Dispatched != 0 {
		t.Fatalf("Reconcile = %+v, %v; want one failed job", res, err)
	}

	checkHoldUnchanged(t, h, &x.q)
	checkHoldDenials(t, h, x.f, x.q.ID, 1)
}

// reconcilerWithNoGates returns the configuration of a reconciler over jobs with
// no function that decides a plan.
func reconcilerWithNoGates(t *testing.T, h Harness, jobs job.Store) job.ReconcilerConfig {
	t.Helper()

	cfg := reconcilerConfig(t, h, jobs)
	cfg.DecidePlan = nil

	return cfg
}

// testPlanWritesOldVersion needs a state version: the state changed after the
// plan, so each write of the plan refuses it.
func testPlanWritesOldVersion(t *testing.T, h Harness) {
	t.Helper()

	x := planFixture(t, h)
	j := plannedAt(x.f.unit, job.OperationApply, writeState(t, h, x.f, false), time.Now())
	j.Phases[1].Decision = nil
	x.q = storedJob(t, h, x.f, j)
	x.e.JobID = string(x.q.ID)

	writeState(t, h, x.f, false)
	checkPlanWrites(t, h, &x, job.ErrPlanStale)
}
