//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package runnerapi_test

import (
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func TestFailedPlanInventory(t *testing.T) {
	t.Parallel()

	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			e := newJobEnv(t, b.open)
			reader, ok := e.store.units.(inventory.Reader)
			if !ok {
				t.Fatal("store has no inventory reader")
			}
			pool := e.createPool()
			unit := unitOf(t, e.store, e.fence, "network")
			j := dispatchPlan(t, e, pool, unit)
			c := job.NewClaimer(
				e.store.jobs,
				e.store.operations,
				e.store.namespaces,
				jobtest.NoGates{},
				job.WithRevisionCheck(testRevisions{}),
			)
			const owner = "runner-1"
			a, err := c.Claim(t.Context(), job.ClaimRequest{
				Owner: owner, Kinds: []durable.Kind{job.RunnerKind(pool)}, MaxVersions: nil,
				Lease: time.Minute, Labels: nil,
			})
			if err != nil || a.Claim.Job != j.ID {
				t.Fatalf("Claim = %s, %v, want job %s", a.Claim.Job, err, j.ID)
			}
			checkRunning(t, e, j.ID, owner)
			checkPlanInventory(t, reader, e.fence.Namespace, unit.UnitID(),
				inventory.StateSince{State: inventory.StateRunning, Since: a.Job.StateChangedAt})

			failed := job.Outcome{LeaseLost: false, Succeeded: false, Message: "plan failed", ResourcesLeft: nil}
			if err = c.Finish(t.Context(), a.Claim, failed); err != nil {
				t.Fatalf("Finish: %v", err)
			}
			got, err := e.store.jobs.Get(t.Context(), j.ID)
			if err != nil || got.Spec.Operation != job.OperationPlan || got.State != job.StateFailed ||
				!got.State.Terminal() {
				t.Fatalf("job after Finish = %s %s, %v, want terminal failed plan", got.Spec.Operation, got.State, err)
			}
			checkPlanInventory(t, reader, e.fence.Namespace, unit.UnitID())
		})
	}
}

func checkPlanInventory(t *testing.T, s inventory.Reader, ns namespace.Name, id string, want ...inventory.StateSince) {
	t.Helper()

	unit, err := s.GetUnit(t.Context(), id)
	if err != nil || unit.UnitID != id || !slices.Equal(unit.StatesOf(), want) {
		t.Fatalf("GetUnit = %s %v, %v, want %s %v", unit.UnitID, unit.StatesOf(), err, id, want)
	}
	checkRows := func(read string, rows []inventory.Entry, err error) {
		t.Helper()

		if err != nil || len(rows) != 1 || rows[0].UnitID != id || !slices.Equal(rows[0].StatesOf(), want) {
			t.Fatalf("%s = %v, %v, want %s %v", read, rows, err, id, want)
		}
	}
	all, err := s.ListUnits(t.Context(), ns)
	checkRows("ListUnits", all, err)

	q := inventory.UnitQuery{
		Namespace: ns, After: "", Limit: 1, Labels: nil, Units: nil, RestrictUnits: false,
		States: nil, RestrictStates: false,
	}
	rows, err := s.QueryUnits(t.Context(), q)
	checkRows("QueryUnits", rows, err)

	q.RestrictStates = true
	for _, state := range []inventory.State{inventory.StateRunning, inventory.StateQueued, inventory.StateFailed} {
		q.States = []inventory.State{state}
		rows, err = s.QueryUnits(t.Context(), q)
		if slices.ContainsFunc(want, func(w inventory.StateSince) bool { return w.State == state }) {
			checkRows(string(state), rows, err)
		} else if err != nil || len(rows) != 0 {
			t.Fatalf("QueryUnits for %s = %v, %v, want no matches", state, rows, err)
		}
	}
}
