package jobtest

import (
	"cmp"
	"errors"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func inventoryCases() []suiteCase {
	return []suiteCase{
		{"QueryUnits requires a live phase claim for running", withInventory(testInventoryRunning)},
		{"QueryUnits tracks queued siblings through cancellation and dispatch", withInventory(testInventoryQueue)},
		{"QueryUnits tracks approval and queued jobs independently", withInventory(testInventoryApproval)},
		{"QueryUnits filters jobs and locks before paging", withInventory(testInventoryPages)},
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

	if err := h.Claimer.Finish(t.Context(), second.Claim, job.Outcome{Succeeded: true, Message: ""}); err != nil {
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
