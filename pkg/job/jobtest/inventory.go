package jobtest

import (
	"cmp"
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func inventoryCases() []suiteCase {
	return []suiteCase{
		{"QueryUnits requires a live phase claim for running", withInventory(testInventoryRunning)},
		{"QueryUnits tracks a live claim across a namespace fence change", withInventory(testInventoryFence)},
		{"QueryUnits drops active jobs after deletion and recreation", withInventory(testInventoryDelete)},
		{"QueryUnits drops stack approval on deletion and recreation", withInventory(testStackApprovalDelete)},
		{"QueryUnits drops workspace approval on deletion and recreation", withInventory(testWorkspaceApprovalDelete)},
		{"QueryUnits drops active workspace jobs on deletion and recreation", withInventory(testWorkspaceActiveDelete)},
		{"QueryUnits tracks queued siblings through cancellation and dispatch", withInventory(testInventoryQueue)},
		{"QueryUnits tracks approval and queued jobs independently", withInventory(testInventoryApproval)},
		{"QueryUnits filters jobs and locks before paging", withInventory(testInventoryPages)},
		{"a job row of another namespace that names the unit shows no state", withInventory(testInventoryForeignJob)},
		{"running needs a claim owner", withInventory(testRunningNeedsOwner)},
		{"running needs a running operation", withInventory(testRunningNeedsRunningOperation)},
		{"running needs a running job", withInventory(testRunningNeedsRunningJob)},
		{"running needs the operation of the job and its phase", withInventory(testRunningNeedsOwnOperation)},
		{"QueryUnits tracks final approval across a namespace fence change", withInventory(testInventoryApprovalFence)},
	}
}

// The SQL harnesses share one store for namespaces and the inventory.
// The reference job store in memory has no inventory projection.
func withInventory(run func(*testing.T, Harness, inventory.Reader)) func(*testing.T, Harness) {
	return func(t *testing.T, h Harness) {
		t.Helper()

		s, ok := h.Namespaces.(inventory.Reader)
		if !ok {
			t.Skip("the harness has no inventory reader")
		}
		run(t, h, s)
	}
}

func checkJobStates(t *testing.T, s inventory.Reader, f fixture, want ...inventory.StateSince) {
	t.Helper()

	rows, err := s.QueryUnits(t.Context(), inventory.UnitQuery{
		Namespace: f.fence.Namespace, After: "", Limit: 1, Labels: nil,
		Units: nil, RestrictUnits: false, States: nil, RestrictStates: false,
	})
	if err != nil || len(rows) != 1 || rows[0].UnitID != f.unit.UnitID() {
		t.Fatalf("QueryUnits = %v, %v, want unit %s", rows, err, f.unit.UnitID())
	}

	unit, err := s.GetUnit(t.Context(), f.unit.UnitID())
	if err != nil || !slices.Equal(unit.StatesOf(), rows[0].StatesOf()) {
		t.Fatalf("GetUnit states = %v, %v, want %v", unit.StatesOf(), err, rows[0].StatesOf())
	}

	all, err := s.ListUnits(t.Context(), f.fence.Namespace)
	if err != nil || len(all) != 1 || !slices.Equal(all[0].StatesOf(), rows[0].StatesOf()) {
		t.Fatalf("ListUnits = %v, %v, want same states as QueryUnits", all, err)
	}

	got := slices.DeleteFunc(rows[0].StatesOf(), func(s inventory.StateSince) bool {
		return s.State == inventory.StateLocked
	})
	if !slices.EqualFunc(got, want, func(a, b inventory.StateSince) bool {
		return a.State == b.State && a.Since.Equal(b.Since)
	}) {
		t.Fatalf("job states = %v, want %v", got, want)
	}
}

func testInventoryQueue(t *testing.T, h Harness, s inventory.Reader) {
	t.Helper()

	f := setUp(t, h)
	other, err := h.Domain.CreateNamespace(t.Context(), "other")
	if err != nil {
		t.Fatalf("CreateNamespace = %v", err)
	}

	unit, err := h.Domain.CreateUnit(t.Context(), other, f.unit.Tool(), f.unit.UnitName())
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}

	create(t, h, fixture{fence: other, unit: unit}, newJob(unit, job.OperationRefresh, ""), nil)
	checkJobStates(t, s, f)

	old := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)
	pause(t, clockStep)
	next := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)
	checkJobStates(t, s, f, inventory.StateSince{State: inventory.StateQueued, Since: old.StateChangedAt})

	apply(t, h, f, change(&old, job.EventCancel))
	queued := inventory.StateSince{State: inventory.StateQueued, Since: next.StateChangedAt}
	checkJobStates(t, s, f, queued)

	fresh, err := h.Domain.BumpFence(t.Context(), f.fence)
	if err != nil {
		t.Fatalf("BumpFence = %v", err)
	}

	_, err = h.Jobs.Apply(t.Context(), change(&next, job.EventCancel), f.fence, nil)
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("cancel with stale fence = %v, want ErrFenced", err)
	}

	checkJobStates(t, s, f, queued)
	f.fence = fresh
	apply(t, h, f, dispatch(&next))
	checkJobStates(t, s, f)
}

func testInventoryApproval(t *testing.T, h Harness, s inventory.Reader) {
	t.Helper()

	f := setUp(t, h)
	j := awaitingApproval(t, h, f)
	waiting := inventory.StateSince{State: inventory.StateAwaitingApproval, Since: j.StateChangedAt}
	checkJobStates(t, s, f, waiting)

	pause(t, clockStep)
	pending := newJob(f.unit, job.OperationPlan, "")
	pending.State = job.StateAwaitingApproval
	later := create(t, h, f, pending, nil)
	other := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)
	first := apply(t, h, f, verdict(&j, "cy", job.VerdictApprove, job.EventApprovalRecorded))
	checkJobStates(t, s, f, waiting, inventory.StateSince{State: inventory.StateQueued, Since: other.StateChangedAt})

	apply(t, h, f, change(&other, job.EventCancel))
	approved := apply(t, h, f, verdict(&first, "di", job.VerdictApprove, job.EventApproved))
	queued := inventory.StateSince{State: inventory.StateQueued, Since: approved.StateChangedAt}
	remaining := inventory.StateSince{State: inventory.StateAwaitingApproval, Since: later.StateChangedAt}
	checkJobStates(t, s, f, remaining, queued)
	apply(t, h, f, change(&later, job.EventCancel))
	checkJobStates(t, s, f, queued)
}

func testInventoryPages(t *testing.T, h Harness, s inventory.Reader) {
	t.Helper()

	f := setUp(t, h)
	names := []string{"database", "web", "cache"}
	units := make([]fixture, 1, 1+len(names))
	units[0] = f

	for _, name := range names {
		u, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", name)
		if err != nil {
			t.Fatalf("CreateUnit = %v", err)
		}

		units = append(units, fixture{fence: f.fence, unit: u})
	}

	slices.SortFunc(units, func(a, b fixture) int { return cmp.Compare(a.unit.UnitID(), b.unit.UnitID()) })

	// Leave the first unit idle so a limit applied before the filter loses a match.
	queued, locked, waiting := units[1], units[2], units[3]
	create(t, h, queued, newJob(queued.unit, job.OperationRefresh, ""), nil)
	lockUnit(t, h, locked)
	awaitingApproval(t, h, waiting)

	page := func(after string, want fixture, states ...inventory.State) {
		t.Helper()

		rows, err := s.QueryUnits(t.Context(), inventory.UnitQuery{
			Namespace: f.fence.Namespace, After: after, Limit: 1, Labels: nil,
			Units: nil, RestrictUnits: false, States: states, RestrictStates: true,
		})
		if err != nil || len(rows) != 1 || rows[0].UnitID != want.unit.UnitID() {
			t.Fatalf("QueryUnits(%v after %q) = %v, %v, want %s", states, after, rows, err, want.unit.UnitID())
		}
	}

	page("", queued, inventory.StateQueued, inventory.StateLocked)
	page(queued.unit.UnitID(), locked, inventory.StateQueued, inventory.StateLocked)
	page("", waiting, inventory.StateAwaitingApproval)
}

func testInventoryRunning(t *testing.T, h Harness, s inventory.Reader) {
	t.Helper()

	f := setUp(t, h)
	j := dispatched(t, h, f, plannedJob{unit: "", op: job.OperationPlan, steps: nil})
	checkJobStates(t, s, f)
	checkRunningFilter(t, s, f, 0)

	first := claim(t, h, runnerOne, longRenew, runnerKind(&j))
	running := inventory.StateSince{State: inventory.StateRunning, Since: jobOf(t, h, j.ID).StateChangedAt}
	checkJobStates(t, s, f, running)
	checkRunningFilter(t, s, f, 1)

	lapse(t, h, &first)
	assertState(t, h, j.ID, job.StateRunning)
	checkJobStates(t, s, f)
	checkRunningFilter(t, s, f, 0)

	second, err := claimAgain(t, h, runnerTwo, runnerKind(&j))
	if err != nil {
		t.Fatalf("takeover: %v", err)
	}
	checkJobStates(t, s, f, running)
	checkRunningFilter(t, s, f, 1)

	endSteps(t, h, &second)

	if err := h.Claimer.Finish(
		t.Context(),
		second.Claim,
		job.Outcome{Succeeded: true, Message: "", ResourcesLeft: nil},
	); err != nil {
		t.Fatalf("finish after takeover: %v", err)
	}
	checkJobStates(t, s, f)
	checkRunningFilter(t, s, f, 0)
}

func checkRunningFilter(t *testing.T, s inventory.Reader, f fixture, want int) {
	t.Helper()

	rows, err := s.QueryUnits(t.Context(), inventory.UnitQuery{
		Namespace: f.fence.Namespace, After: "", Limit: 1, Labels: nil,
		Units: nil, RestrictUnits: false, States: []inventory.State{inventory.StateRunning}, RestrictStates: true,
	})
	if err != nil || len(rows) != want {
		t.Fatalf("running filter returned %v, %v, want %d units", rows, err, want)
	}
}

// foreignPageLimit is the page limit of the reads of the case of a foreign
// job: larger than the count of the units of the namespace.
const foreignPageLimit = 10

// testInventoryForeignJob puts job rows of the namespace beta on a unit of the
// namespace acme, as a restore can leave them: a job row names its unit by the
// unit ID only. Each read of acme must show no wait of beta on the unit, and a
// state filter must not match the unit.
func testInventoryForeignJob(t *testing.T, h Harness, s inventory.Reader) {
	t.Helper()

	f := setUp(t, h)

	beta, err := h.Domain.CreateNamespace(t.Context(), "beta")
	if err != nil {
		t.Fatalf("CreateNamespace = %v", err)
	}

	unit, err := h.Domain.CreateUnit(t.Context(), beta, f.unit.Tool(), "beta-network")
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}

	other := fixture{fence: beta, unit: unit}
	run := dispatched(t, h, other, plannedJob{unit: "", op: job.OperationPlan, steps: nil})
	claim(t, h, runnerOne, longRenew, runnerKind(&run))

	queued := create(t, h, other, newJob(unit, job.OperationRefresh, ""), nil)
	waiting := awaitingApproval(t, h, other)

	for _, id := range []job.ID{run.ID, queued.ID, waiting.ID} {
		if setErr := h.Domain.SetJobUnitID(t.Context(), id, f.unit.UnitID()); setErr != nil {
			t.Fatalf("SetJobUnitID = %v", setErr)
		}
	}

	// Each read reports its own failure, so that one run shows each read
	// that a missing guard breaks.
	checkForeignReads(t, s, f)
	checkForeignFilters(t, s, f)
}

// checkForeignReads checks that ListUnits, GetUnit and QueryUnits of the
// namespace of f return the unit of f with no job wait.
func checkForeignReads(t *testing.T, s inventory.Reader, f fixture) {
	t.Helper()

	all, err := s.ListUnits(t.Context(), f.fence.Namespace)
	if err != nil || len(all) != 1 {
		t.Errorf("ListUnits = %v, %v, want unit %s", all, err, f.unit.UnitID())
	} else {
		checkNoWait(t, "ListUnits", all[0])
	}

	if e, getErr := s.GetUnit(t.Context(), f.unit.UnitID()); getErr != nil {
		t.Errorf("GetUnit = %v", getErr)
	} else {
		checkNoWait(t, "GetUnit", e)
	}

	rows, err := s.QueryUnits(t.Context(), inventory.UnitQuery{
		Namespace: f.fence.Namespace, After: "", Limit: foreignPageLimit, Labels: nil,
		Units: nil, RestrictUnits: false, States: nil, RestrictStates: false,
	})
	if err != nil || len(rows) != 1 {
		t.Errorf("QueryUnits = %v, %v, want unit %s", rows, err, f.unit.UnitID())
	} else {
		checkNoWait(t, "QueryUnits", rows[0])
	}
}

// checkForeignFilters checks that a filter by running, queued or
// awaiting-approval matches no unit of the namespace of f.
func checkForeignFilters(t *testing.T, s inventory.Reader, f fixture) {
	t.Helper()

	for _, st := range []inventory.State{
		inventory.StateRunning, inventory.StateQueued, inventory.StateAwaitingApproval,
	} {
		rows, err := s.QueryUnits(t.Context(), inventory.UnitQuery{
			Namespace: f.fence.Namespace, After: "", Limit: foreignPageLimit, Labels: nil,
			Units: nil, RestrictUnits: false, States: []inventory.State{st}, RestrictStates: true,
		})
		if err != nil || len(rows) != 0 {
			t.Errorf("QueryUnits(state %s) = %v, %v, want no unit", st, rows, err)
		}
	}
}

// checkNoWait fails the test when e shows a job wait.
func checkNoWait(t *testing.T, read string, e inventory.Entry) {
	t.Helper()

	for _, st := range e.StatesOf() {
		if st.State != inventory.StateLocked {
			t.Errorf("%s shows the state %s of a job of beta on the unit of acme", read, st.State)
		}
	}
}

// liveRunning dispatches a plan job on the unit of f and claims its phase
// with a long lease: the job runs with a live claim.
func liveRunning(t *testing.T, h Harness, s inventory.Reader, f fixture) job.Assignment {
	t.Helper()

	j := dispatched(t, h, f, plannedJob{unit: "", op: job.OperationPlan, steps: nil})
	a := claim(t, h, runnerOne, longRenew, runnerKind(&j))
	checkUnitRunning(t, s, f.fence.Namespace, f.unit.UnitID(), runningShown)

	return a
}

// runningWant is what checkUnitRunning expects of a unit.
type runningWant int

const (
	// runningShown expects the unit to show running.
	runningShown runningWant = iota
	// runningHidden expects the unit to show no running.
	runningHidden
)

// checkUnitRunning checks that ListUnits, GetUnit, QueryUnits and the filter by
// running of ns agree on whether the unit unitID shows running. Each read
// reports its own failure.
func checkUnitRunning(t *testing.T, s inventory.Reader, ns namespace.Name, unitID string, expect runningWant) {
	t.Helper()

	want := expect == runningShown

	all, err := s.ListUnits(t.Context(), ns)
	if got, found := findUnit(all, unitID); err != nil || !found || showsRunning(&got) != want {
		t.Errorf("ListUnits = %v, %v, want unit %s with running %t", all, err, unitID, want)
	}

	e, err := s.GetUnit(t.Context(), unitID)
	if err != nil || showsRunning(&e) != want {
		t.Errorf("GetUnit = %v, %v, want running %t", e.StatesOf(), err, want)
	}

	rows, err := s.QueryUnits(t.Context(), inventory.UnitQuery{
		Namespace: ns, After: "", Limit: foreignPageLimit, Labels: nil,
		Units: nil, RestrictUnits: false, States: nil, RestrictStates: false,
	})
	if got, found := findUnit(rows, unitID); err != nil || !found || showsRunning(&got) != want {
		t.Errorf("QueryUnits = %v, %v, want unit %s with running %t", rows, err, unitID, want)
	}

	filtered, err := s.QueryUnits(t.Context(), inventory.UnitQuery{
		Namespace: ns, After: "", Limit: foreignPageLimit, Labels: nil,
		Units: nil, RestrictUnits: false, States: []inventory.State{inventory.StateRunning}, RestrictStates: true,
	})
	match := slices.ContainsFunc(filtered, func(e inventory.Entry) bool { return e.UnitID == unitID })

	if err != nil || match != want {
		t.Errorf("QueryUnits(state running) = %v, %v, want a match %t", filtered, err, want)
	}
}

// testRunningNeedsOwner clears the owner of a live claim, as a restore can
// leave it, and keeps the state and the expiry: the unit shows no running.
func testRunningNeedsOwner(t *testing.T, h Harness, s inventory.Reader) {
	t.Helper()

	f := setUp(t, h)
	a := liveRunning(t, h, s, f)

	err := h.Domain.SetOperationClaim(t.Context(), a.Claim.Claim.Operation, "running", "", time.Now().Add(longRenew))
	if err != nil {
		t.Fatalf("SetOperationClaim = %v", err)
	}

	checkUnitRunning(t, s, f.fence.Namespace, f.unit.UnitID(), runningHidden)
}

// testRunningNeedsRunningOperation puts the operation of a live claim back
// to pending and keeps its owner and expiry: the unit shows no running.
func testRunningNeedsRunningOperation(t *testing.T, h Harness, s inventory.Reader) {
	t.Helper()

	f := setUp(t, h)
	a := liveRunning(t, h, s, f)

	err := h.Domain.SetOperationClaim(
		t.Context(),
		a.Claim.Claim.Operation,
		"pending",
		runnerOne,
		time.Now().Add(longRenew),
	)
	if err != nil {
		t.Fatalf("SetOperationClaim = %v", err)
	}

	checkUnitRunning(t, s, f.fence.Namespace, f.unit.UnitID(), runningHidden)
}

// testRunningNeedsRunningJob gives a queued job a live operation with the
// start key of its own phase: the job does not run, so the unit shows no
// running.
func testRunningNeedsRunningJob(t *testing.T, h Harness, s inventory.Reader) {
	t.Helper()

	f := setUp(t, h)
	queued := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)

	op, _, err := h.Durable.Start(t.Context(), durable.StartRequest{
		Key: job.PhaseKey(queued.ID, queued.Current), Kind: runnerKind(&queued), Version: 1, Input: nil,
	})
	if err != nil {
		t.Fatalf("durable Start = %v", err)
	}

	err = h.Domain.SetOperationClaim(t.Context(), op.ID, "running", runnerOne, time.Now().Add(longRenew))
	if err != nil {
		t.Fatalf("SetOperationClaim = %v", err)
	}

	if err := h.Domain.SetJobOperation(t.Context(), queued.ID, op.ID); err != nil {
		t.Fatalf("SetJobOperation = %v", err)
	}

	checkUnitRunning(t, s, f.fence.Namespace, f.unit.UnitID(), runningHidden)
}

// testRunningNeedsOwnOperation points a running job whose claim lapsed at the
// live operation of another job on another unit: the operation is not the
// one of the job and its phase, so the unit of the job shows no running.
func testRunningNeedsOwnOperation(t *testing.T, h Harness, s inventory.Reader) {
	t.Helper()

	f := setUp(t, h)
	live := liveRunning(t, h, s, f)

	unit, err := h.Domain.CreateUnit(t.Context(), f.fence, f.unit.Tool(), "storage")
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}

	other := fixture{fence: f.fence, unit: unit}
	stale := dispatched(t, h, other, plannedJob{unit: "", op: job.OperationPlan, steps: nil})
	lapsed := claim(t, h, runnerTwo, longRenew, runnerKind(&stale))
	lapse(t, h, &lapsed)
	assertState(t, h, stale.ID, job.StateRunning)
	checkUnitRunning(t, s, f.fence.Namespace, unit.UnitID(), runningHidden)

	if err := h.Domain.SetJobOperation(t.Context(), stale.ID, live.Claim.Claim.Operation); err != nil {
		t.Fatalf("SetJobOperation = %v", err)
	}

	checkUnitRunning(t, s, f.fence.Namespace, unit.UnitID(), runningHidden)
	checkUnitRunning(t, s, f.fence.Namespace, f.unit.UnitID(), runningShown)
}

// findUnit returns the entry of unitID in entries, and whether entries hold
// that unit.
func findUnit(entries []inventory.Entry, unitID string) (inventory.Entry, bool) {
	for i := range entries {
		if entries[i].UnitID == unitID {
			return entries[i], true
		}
	}

	var none inventory.Entry

	return none, false
}

// showsRunning reports whether e shows running.
func showsRunning(e *inventory.Entry) bool {
	return slices.ContainsFunc(e.StatesOf(), func(st inventory.StateSince) bool {
		return st.State == inventory.StateRunning
	})
}

func testInventoryDelete(t *testing.T, h Harness, s inventory.Reader) {
	t.Helper()

	fence, err := h.Domain.CreateNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	createStack := func() fixture {
		t.Helper()

		unit, err := h.Domain.CreateUnit(t.Context(), fence, "pulumi", "web/prod")
		if err != nil {
			t.Fatal(err)
		}
		return fixture{fence: fence, unit: unit}
	}

	f := createStack()
	a := liveRunning(t, h, s, f)
	queued := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)
	checkJobStates(t, s, f,
		inventory.StateSince{State: inventory.StateRunning, Since: jobOf(t, h, a.Job.ID).StateChangedAt},
		inventory.StateSince{State: inventory.StateQueued, Since: queued.StateChangedAt})

	if err := h.Domain.RemoveUnit(t.Context(), fence, f.unit); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetUnit(t.Context(), f.unit.UnitID()); !errors.Is(err, inventory.ErrUnitNotFound) {
		t.Fatalf("GetUnit after deletion = %v, want ErrUnitNotFound", err)
	}
	checkForeignFilters(t, s, f)

	next := createStack()
	if next.unit.UnitID() == f.unit.UnitID() {
		t.Fatal("the new stack reused the deleted stack ID")
	}
	assertState(t, h, queued.ID, job.StateQueued)
	assertState(t, h, a.Job.ID, job.StateRunning)
	checkJobStates(t, s, next)
	checkForeignFilters(t, s, next)
}

func testStackApprovalDelete(t *testing.T, h Harness, s inventory.Reader) {
	t.Helper()

	fence, err := h.Domain.CreateNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	unit, err := h.Domain.CreateUnit(t.Context(), fence, "pulumi", "web/prod")
	if err != nil {
		t.Fatal(err)
	}

	pending := newJob(unit, job.OperationPlan, "")
	pending.Spec.Steps[0].Name = "preview"
	pending.Spec.Steps[0].Args = []string{"pulumi", "preview", "--non-interactive", "--stack=acme/web/prod"}
	pending.Phases[0].Gates = standardApprovalGates()
	// The first phase has no previous plan to bind to the approval.
	pending.Phases[0].Gates[0].BindPlan = false
	checkApprovalDelete(t, h, s, fixture{fence: fence, unit: unit}, pending)
}

func testWorkspaceApprovalDelete(t *testing.T, h Harness, s inventory.Reader) {
	t.Helper()

	f := setUp(t, h)
	// The plan fixture holds a workspace lock. Use the approval transition
	// on an unlocked workspace so that the store can delete it.
	pending := newJob(f.unit, job.OperationApply, "")
	pending.Current = 1
	pending.Phases[1].Gates = standardApprovalGates()
	checkApprovalDelete(t, h, s, f, pending)
}

func checkApprovalDelete(t *testing.T, h Harness, s inventory.Reader, f fixture, pending *job.Job) {
	t.Helper()

	queued := create(t, h, f, pending, nil)
	// Keep the creation time distinct from the approval transition.
	if h.AgeJob != nil {
		h.AgeJob(t, queued.ID, time.Hour)
	}
	j := apply(t, h, f, change(&queued, job.EventNeedApproval))
	assertState(t, h, j.ID, job.StateAwaitingApproval)
	checkJobStates(t, s, f, inventory.StateSince{State: inventory.StateAwaitingApproval, Since: j.StateChangedAt})

	checkApprovalFilter(t, s, f, j.StateChangedAt)

	if err := h.Domain.RemoveUnit(t.Context(), f.fence, f.unit); err != nil {
		t.Fatal(err)
	}
	assertState(t, h, j.ID, job.StateAwaitingApproval)
	checkWorkspaceDeleted(t, s, f)

	unit, err := h.Domain.CreateUnit(t.Context(), f.fence, f.unit.Tool(), f.unit.UnitName())
	if err != nil {
		t.Fatal(err)
	}
	if unit.UnitID() == "" || unit.UnitID() == f.unit.UnitID() || unit.UnitName() != f.unit.UnitName() {
		t.Fatal("the replacement needs the same name and a new ID")
	}
	if _, err = s.GetUnit(t.Context(), f.unit.UnitID()); !errors.Is(err, inventory.ErrUnitNotFound) {
		t.Fatalf("GetUnit of original unit after recreation = %v, want ErrUnitNotFound", err)
	}
	stored := jobOf(t, h, j.ID)
	if stored.State != job.StateAwaitingApproval || stored.Spec.Unit.UnitID() != f.unit.UnitID() {
		t.Fatalf("job %s = %s on %s, want awaiting approval on %s",
			j.ID, stored.State, stored.Spec.Unit.UnitID(), f.unit.UnitID())
	}
	next := fixture{fence: f.fence, unit: unit}
	checkJobStates(t, s, next)
	checkForeignFilters(t, s, next)
}

func checkApprovalFilter(t *testing.T, s inventory.Reader, f fixture, since time.Time) {
	t.Helper()

	q := inventory.UnitQuery{
		Namespace:      f.fence.Namespace,
		After:          "",
		Limit:          foreignPageLimit,
		Labels:         nil,
		Units:          nil,
		RestrictUnits:  false,
		States:         []inventory.State{inventory.StateAwaitingApproval},
		RestrictStates: true,
	}
	rows, err := s.QueryUnits(t.Context(), q)
	if err != nil || len(rows) != 1 || rows[0].UnitID != f.unit.UnitID() {
		t.Fatalf("QueryUnits awaiting approval = %v, %v, want unit %s", rows, err, f.unit.UnitID())
	}
	states := rows[0].StatesOf()
	if len(states) != 1 || states[0].State != inventory.StateAwaitingApproval || !states[0].Since.Equal(since) {
		t.Fatalf("filtered states = %v, want awaiting approval since %v", states, since)
	}
}

func checkWorkspaceDeleted(t *testing.T, s inventory.Reader, f fixture) {
	t.Helper()

	if _, err := s.GetUnit(t.Context(), f.unit.UnitID()); !errors.Is(err, inventory.ErrUnitNotFound) {
		t.Fatalf("GetUnit after deletion = %v, want ErrUnitNotFound", err)
	}
	all, err := s.ListUnits(t.Context(), f.fence.Namespace)
	if err != nil || len(all) != 0 {
		t.Fatalf("ListUnits after deletion = %v, %v, want no units", all, err)
	}
	rows, err := s.QueryUnits(t.Context(), inventory.UnitQuery{
		Namespace: f.fence.Namespace, After: "", Limit: foreignPageLimit, Labels: nil,
		Units: nil, RestrictUnits: false, States: nil, RestrictStates: false,
	})
	if err != nil || len(rows) != 0 {
		t.Fatalf("QueryUnits after deletion = %v, %v, want no units", rows, err)
	}
	checkForeignFilters(t, s, f)
}
