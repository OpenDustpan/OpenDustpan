//go:build e2e

package e2e_test

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestInventoryRunningJob follows one workspace through the signed poll and
// the end of the claim. Only the server binary schedules dispatch after unlock.
func TestInventoryRunningJob(t *testing.T) {
	t.Parallel()

	if !e2e.UseBinaryServer() {
		t.Skip("needs E2E_SERVER=binary for the job.reconcile schedule")
	}

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store)
			inventoryRunningJob(t, env)
		})
	}
}

func inventoryRunningJob(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()
	pool := makeLoopPool(t, env)
	lock := "/api/inventory/unit-lock?unit=" + url.QueryEscape("opentofu:"+e2e.Namespace+"/"+loopUnit)
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "lock the workspace", Method: http.MethodPut, Path: lock,
		Body: `{"reason":"change window closed"}`, Want: http.StatusOK, Scheme: "", Check: nil,
	})

	id := startLoopJob(t, env)
	var unitID string
	check := func(state, badge string) {
		t.Helper()

		env.APIStepA(ctx, t, e2e.APIStepSpec{
			UserAgent: jobsAgent, Name: "read the " + state + " job", Method: http.MethodGet,
			Path: jobPath(e2e.Namespace, id), Body: "", Want: http.StatusOK, Scheme: "token",
			Check: claimedJobState(id, state),
		})
		unit := loopWorkspace(t, readInventoryUnits(ctx, t, env, e2e.Namespace))
		if unitID == "" {
			unitID = unit.UnitID
		}
		if unit.UnitID != unitID {
			t.Fatalf("workspace ID changed while the job was %s", state)
		}
		since := workspaceJobSince(t, unit.States, badge)
		filtered := readInventoryUnitsQuery(ctx, t, env, e2e.Namespace, "state=running")
		checkRunningFilter(t, filtered, state, unitID, since)
	}

	check("queued", "queued")
	waitsForLock(ctx, t, env, id)
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "unlock the workspace", Method: http.MethodDelete, Path: lock,
		Body: "", Want: http.StatusNoContent, Scheme: "", Check: nil,
	})
	waitsForDispatch(ctx, t, env, id)
	check("dispatched", "")

	runner := env.JoinFakeRunner(ctx, t, e2e.Namespace, pool, "builder")
	work := runner.Poll(ctx, t, pollWait)
	if work == nil || work.Job != id || work.Operation == "" || work.Token <= 0 || work.ExpiresAt.IsZero() {
		t.Fatal("the poll did not claim the plan job")
	}
	check("running", "running")

	// A successful handoff after the reads proves the runner still holds the claim.
	handoff := runner.Handoff(ctx, t, work.Operation)
	launcher := env.OpenSession(ctx, t, handoff)
	if launcher.Assignment.Job != id || len(launcher.Assignment.Steps) == 0 {
		t.Fatal("want the steps of the claimed job")
	}

	run := launched{env: env, job: id, handoff: handoff, launcher: launcher}
	for _, step := range launcher.Assignment.Steps {
		run.writesTheStep(ctx, t, step.Name, []byte("plan\n"))
	}
	wantNoContent(t, "finish the plan", func() (int, []byte) {
		return launcher.Post(
			ctx,
			t,
			protocol.PathSessionFinish,
			protocol.Finish{Succeeded: true, Message: "", ResourcesLeft: nil, LeaseLost: false},
		)
	})
	check("succeeded", "")
}

func loopWorkspace(t *testing.T, units []inventoryUnitDoc) inventoryUnitDoc {
	t.Helper()

	if len(units) != 1 {
		t.Fatalf("inventory has %d units, want one workspace", len(units))
	}
	unit := units[0]
	if unit.Tool != "OpenTofu" || unit.Namespace != e2e.Namespace || unit.Name != loopUnit ||
		unit.Reference != "opentofu:"+e2e.Namespace+"/"+loopUnit || unit.UnitID == "" {
		t.Fatalf("want workspace %s with its stable ID", loopUnit)
	}

	return unit
}

func checkRunningFilter(t *testing.T, units []inventoryUnitDoc, state, unitID, since string) {
	t.Helper()

	if state != "running" {
		if units == nil || len(units) != 0 {
			t.Fatalf("state=running must return an empty array while the job is %s", state)
		}

		return
	}

	unit := loopWorkspace(t, units)
	if unit.UnitID != unitID {
		t.Fatal("state=running must return only the claimed workspace")
	}
	if workspaceJobSince(t, unit.States, "running") != since {
		t.Fatal("state=running changed the start time of the running state")
	}
}

func workspaceJobSince(t *testing.T, states []inventoryStateDoc, want string) string {
	t.Helper()

	var got inventoryStateDoc
	for _, state := range states {
		if state.State != "queued" && state.State != "running" {
			continue
		}
		if got.State != "" {
			t.Fatal("multiple queued or running states")
		}
		if _, err := time.Parse(time.RFC3339, state.Since); err != nil {
			t.Fatalf("invalid %s start time", state.State)
		}
		got = state
	}
	if got.State != want {
		t.Fatalf("workspace job state = %q, want %q", got.State, want)
	}

	return got.Since
}
