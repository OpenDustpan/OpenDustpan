//go:build e2e

//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package e2e_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// errLateResult reports a job or a workspace that is not as it must be after a late
// result.
var errLateResult = errors.New("incorrect end of a late result")

// TestLateResultKeepsTheStateLock sends the result of an apply whose launcher
// counted the claim as lost, while the claim is live on the server. The step began,
// has no end, and holds the state lock of the workspace. The job fails, and the lock
// stays: also a person who can write the state does not release it with a normal
// unlock.
func TestLateResultKeepsTheStateLock(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			lateResultKeepsTheStateLock(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
		})
	}
}

func lateResultKeepsTheStateLock(t *testing.T, env *e2e.Env) {
	t.Helper()

	const reason = "step init has no known end: the claim is lost"

	ctx := t.Context()
	run, issued := jobTokenOfAJob(t, env)
	ws := env.WorkspaceIDByName(ctx, t, jobsUnit)

	mergeLock(t, env, ws, "lock", env.TokenA())
	base := declareMerge(t, env, ws, env.TokenA(), mergeState{serial: 1, resources: ""})
	base.put(t, env)
	mergeLock(t, env, ws, "unlock", env.TokenA())

	// Only a job with an apply phase registers a claim.
	env.PassApplyOfJob(ctx, t, run.job)
	mergeRun{env: env, ws: ws, base: base.id}.register(t, run.job, issued.Token, "aws_instance.a")
	mergeLock(t, env, ws, "lock", issued.Token)

	wantNoContent(t, "begin the step", func() (int, []byte) {
		return run.launcher.Post(
			ctx, t, pathOf(protocol.PathSessionStepBegin, run.launcher.Assignment.Steps[0].Name, 0), nil,
		)
	})
	wantNoContent(t, "send the late result", func() (int, []byte) {
		return run.launcher.Post(ctx, t, protocol.PathSessionFinish,
			protocol.Finish{Succeeded: false, Message: reason, ResourcesLeft: nil, LeaseLost: true})
	})

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "read the job of the late result", Method: http.MethodGet,
		Path: jobPath(e2e.Namespace, run.job), Body: "", Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error {
			var doc struct {
				State  string `json:"state"`
				Reason string `json:"reason"`
			}

			if err := json.Unmarshal([]byte(body), &doc); err != nil || doc.State != "failed" || doc.Reason != reason {
				return fmt.Errorf("%w: the job is %q, %q: %w", errLateResult, doc.State, doc.Reason, err)
			}

			return nil
		},
	})

	status, body, err := env.TFEStatus(
		ctx, env.TokenA(), http.MethodPost, "/api/v2/workspaces/"+ws+"/actions/unlock", `{"data":{}}`,
	)
	if err != nil || status != http.StatusConflict || !strings.Contains(body, `"code":"workspace.locked"`) {
		t.Errorf("unlock by the person = %d %s, %v, want 409 for the lock", status, body, err)
	}

	status, body, err = env.TFEStatus(ctx, env.TokenA(), http.MethodGet, "/api/v2/workspaces/"+ws, "")

	if err != nil || status != http.StatusOK || !strings.Contains(body, `"locked":true`) {
		t.Errorf("the workspace after the late result = %d %s, %v, want the lock", status, body, err)
	}
}
