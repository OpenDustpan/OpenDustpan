//go:build e2e

package e2e_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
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

	workspace := jobWorkspace(t, loopUnit, readInventoryUnits(ctx, t, env, e2e.Namespace))
	id := startLoopJob(t, env)
	check := func(state, badge string) {
		t.Helper()

		env.APIStepA(ctx, t, e2e.APIStepSpec{
			UserAgent: jobsAgent, Name: "read the " + state + " job", Method: http.MethodGet,
			Path: jobPath(e2e.Namespace, id), Body: "", Want: http.StatusOK, Scheme: "token",
			Check: claimedJobState(id, state),
		})
		checkJobInventory(ctx, t, env, workspace, badge)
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
	for i := range launcher.Assignment.Steps {
		step := &launcher.Assignment.Steps[i]
		run.writesTheStep(ctx, t, step.Name, []byte("plan\n"))
	}
	run.storesThePlan(ctx, t)
	wantNoContent(t, "finish the plan", func() (int, []byte) {
		return launcher.Post(
			ctx,
			t,
			protocol.PathSessionFinish,
			protocol.Finish{Succeeded: true, Message: "", ResourcesLeft: nil, LeaseLost: false, UnstoredState: nil},
		)
	})
	check("succeeded", "")
}

func jobWorkspace(t *testing.T, name string, units []inventoryUnitDoc) inventoryUnitDoc {
	t.Helper()

	return jobWorkspaceOf(t, "OpenTofu", name, units)
}

// jobWorkspaceOf returns the only inventory unit of tool with name.
func jobWorkspaceOf(t *testing.T, tool, name string, units []inventoryUnitDoc) inventoryUnitDoc {
	t.Helper()

	if len(units) != 1 {
		t.Fatalf("inventory has %d units, want one unit", len(units))
	}
	unit := units[0]
	if unit.Tool != tool || unit.Namespace != e2e.Namespace || unit.Name != name ||
		unit.Reference != strings.ToLower(tool)+":"+e2e.Namespace+"/"+name || unit.UnitID == "" {
		t.Fatalf("want %s unit %s with its stable ID", tool, name)
	}

	return unit
}

func checkJobInventory(
	ctx context.Context,
	t *testing.T,
	env *e2e.Env,
	workspace inventoryUnitDoc,
	badge string,
) string {
	t.Helper()

	unit := jobWorkspaceOf(t, workspace.Tool, workspace.Name, readInventoryUnits(ctx, t, env, e2e.Namespace))
	if unit.UnitID != workspace.UnitID {
		t.Fatal("workspace ID changed during the job")
	}
	since := workspaceJobSince(t, unit.States, badge)
	for _, filter := range []string{"running", "queued"} {
		units := readInventoryUnitsQuery(ctx, t, env, e2e.Namespace, "state="+filter)
		if filter != badge {
			if units == nil || len(units) != 0 {
				t.Fatalf("state=%s must return an empty array for job state %q", filter, badge)
			}

			continue
		}

		match := jobWorkspaceOf(t, workspace.Tool, workspace.Name, units)
		if match.UnitID != workspace.UnitID {
			t.Fatalf("state=%s returned a different workspace", filter)
		}
		if workspaceJobSince(t, match.States, filter) != since {
			t.Fatalf("state=%s changed the start time", filter)
		}
	}
	return since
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
