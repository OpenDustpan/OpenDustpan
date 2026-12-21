//go:build e2e

package e2e_test

import (
	"encoding/json"
	"fmt"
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
	check := func(state, badge string) {
		t.Helper()

		env.APIStepA(ctx, t, e2e.APIStepSpec{
			UserAgent: jobsAgent, Name: "read the " + state + " job", Method: http.MethodGet,
			Path: jobPath(e2e.Namespace, id), Body: "", Want: http.StatusOK, Scheme: "token",
			Check: claimedJobState(id, state),
		})
		env.APIStepA(ctx, t, e2e.APIStepSpec{
			UserAgent: jobsAgent, Name: "read inventory for the " + state + " job", Method: http.MethodGet,
			Path: unitsRoute, Body: "", Want: http.StatusOK, Scheme: "token", Check: workspaceJobState(badge),
		})
	}

	check("queued", "queued")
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
		return launcher.Post(ctx, t, protocol.PathSessionFinish, protocol.Finish{Succeeded: true, Message: ""})
	})
	check("succeeded", "")
}

func workspaceJobState(want string) func(string) error {
	return func(body string) error {
		var page unitStates
		if err := json.Unmarshal([]byte(body), &page); err != nil {
			return fmt.Errorf("decode units: %w", err)
		}

		if len(page.Units) != 1 || page.Units[0].Name != loopUnit {
			return fmt.Errorf("%w: want only workspace %s", errJobDoc, loopUnit)
		}

		return checkWorkspaceJobStates(page.Units[0].States, want)
	}
}

func checkWorkspaceJobStates(states []unitState, want string) error {
	var got string
	for _, state := range states {
		if state.State != "queued" && state.State != "running" {
			continue
		}
		if got != "" {
			return fmt.Errorf("%w: multiple queued or running states", errJobDoc)
		}
		if _, err := time.Parse(time.RFC3339, state.Since); err != nil {
			return fmt.Errorf("%w: invalid %s start time", errJobDoc, state.State)
		}
		got = state.State
	}
	if got != want {
		return fmt.Errorf("%w: workspace job state = %q, want %q", errJobDoc, got, want)
	}

	return nil
}
