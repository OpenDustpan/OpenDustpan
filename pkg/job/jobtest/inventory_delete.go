package jobtest

import (
	"errors"
	"reflect"
	"testing"

	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
)

func testWorkspaceActiveDelete(t *testing.T, h Harness, s inventory.Reader) {
	t.Helper()

	f := setUp(t, h)
	// The runner claims the plan before the tool takes a workspace lock.
	a := liveRunning(t, h, s, f)
	second := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)
	running := jobOf(t, h, a.Job.ID)
	queued := jobOf(t, h, second.ID)
	op := opOfPhase(t, h, &running)
	if running.Spec.Unit.UnitID() != f.unit.UnitID() || queued.Spec.Unit.UnitID() != f.unit.UnitID() {
		t.Fatal("both jobs must refer to the original workspace ID")
	}
	checkRunning(t, h, "claim", &a, running.Version)
	assertState(t, h, queued.ID, job.StateQueued)
	checkJobStates(t, s, f,
		inventory.StateSince{State: inventory.StateRunning, Since: running.StateChangedAt},
		inventory.StateSince{State: inventory.StateQueued, Since: queued.StateChangedAt})
	checkActiveWorkspaceFilters(t, s, f)

	checkOriginal := func() {
		t.Helper()

		if !reflect.DeepEqual(running, jobOf(t, h, running.ID)) || !reflect.DeepEqual(queued, jobOf(t, h, queued.ID)) {
			t.Error("a job of the original workspace changed")
		}
		if !reflect.DeepEqual(op, opOfPhase(t, h, &running)) {
			t.Error("the claimed operation of the original workspace changed")
		}
	}

	if err := h.Domain.RemoveUnit(t.Context(), f.fence, f.unit); err != nil {
		t.Fatal(err)
	}
	checkWorkspaceDeleted(t, s, f)
	checkOriginal()

	checkRecreatedWorkspace(t, h, s, f)
	checkOriginal()
}

func checkRecreatedWorkspace(t *testing.T, h Harness, s inventory.Reader, f fixture) {
	t.Helper()

	unit, err := h.Domain.CreateUnit(t.Context(), f.fence, f.unit.Tool(), f.unit.UnitName())
	if err != nil {
		t.Fatal(err)
	}
	if unit.UnitID() == "" || unit.UnitID() == f.unit.UnitID() {
		t.Fatal("the replacement workspace needs a new ID")
	}
	if _, err = s.GetUnit(t.Context(), f.unit.UnitID()); !errors.Is(err, inventory.ErrUnitNotFound) {
		t.Fatalf("GetUnit of original workspace after recreation = %v, want ErrUnitNotFound", err)
	}
	replacement, err := s.GetUnit(t.Context(), unit.UnitID())
	if err != nil || replacement.Name != f.unit.UnitName() || replacement.Namespace != f.fence.Namespace ||
		replacement.Tool != f.unit.Tool() || replacement.UnitID != unit.UnitID() || len(replacement.StatesOf()) != 0 {
		t.Fatalf(
			"GetUnit after recreation = %v, %v, want the same workspace name with a new ID and no states",
			replacement,
			err,
		)
	}
	next := fixture{fence: f.fence, unit: unit}
	checkJobStates(t, s, next)
	checkForeignFilters(t, s, next)
}

func checkActiveWorkspaceFilters(t *testing.T, s inventory.Reader, f fixture) {
	t.Helper()

	for _, state := range []inventory.State{inventory.StateRunning, inventory.StateQueued} {
		rows, err := s.QueryUnits(t.Context(), inventory.UnitQuery{
			Namespace: f.fence.Namespace, After: "", Limit: foreignPageLimit, Labels: nil,
			Units: nil, RestrictUnits: false, States: []inventory.State{state}, RestrictStates: true,
		})
		if err != nil || len(rows) != 1 || rows[0].UnitID != f.unit.UnitID() || !rows[0].HasState(state) ||
			rows[0].HasState(inventory.StateLocked) {
			t.Fatalf("QueryUnits(state %s) = %v, %v, want the unlocked workspace", state, rows, err)
		}
	}
}
