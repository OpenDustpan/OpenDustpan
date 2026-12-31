//go:build e2e

package e2e_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestJobDestroyResult proves what a developer sees at the end of a destroy job on each
// store: the job is green only when the state holds no resource.
func TestJobDestroyResult(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}

	for _, store := range stores {
		t.Run(string(store)+"/opentofu", func(t *testing.T) {
			t.Parallel()
			destroyResultOfWorkspace(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
		})

		for _, tc := range stackDestroys() {
			t.Run(string(store)+"/pulumi_"+tc.name, func(t *testing.T) {
				t.Parallel()
				destroyResultOfStack(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store), &tc)
			})
		}
	}
}

// destroyResultOfWorkspace ends two destroy jobs of a workspace. The state holds one
// resource at the end of the first job and none at the end of the second one.
func destroyResultOfWorkspace(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()
	partial, partialToken := jobTokenOfAJob(t, env)
	ws := env.WorkspaceIDByName(ctx, t, jobsUnit)

	mergeLock(t, env, ws, "lock", env.TokenA())
	left := declareMerge(t, env, ws, env.TokenA(), mergeState{
		serial:    1,
		resources: `{"mode":"managed","type":"aws_instance","name":"a","provider":"aws","instances":[{"attributes":{"id":"a"}}]}`,
	})
	left.put(t, env)
	mergeLock(t, env, ws, "unlock", env.TokenA())

	// Only a job with an apply phase registers a claim.
	env.PassDestroyOfJob(ctx, t, partial.job)
	mergeRun{env: env, ws: ws, base: left.id}.register(t, partial.job, partialToken.Token, "aws_instance.a")
	partial.endsAsDestroy(t, "failed", "the destroy left 1 resource in the state")

	// The failed destroy left the workspace hold open. Release it, then store
	// the empty state on the lineage that the release fence writes.
	releaser := changeOrderPerson(ctx, t, env, personGrants{name: "release", role: "admin", unitRole: ""})
	releaseBody := fmt.Sprintf(`{"jobs":[%q],"reason":"I checked the real resources before release"}`, partial.job)
	status, answer, err := env.APIStatusAs(ctx, releaser, http.MethodPost,
		"/api/dustpan/v1/namespaces/"+e2e.Namespace+"/units/"+ws+"/change-hold/release", releaseBody)
	if err != nil || status != http.StatusNoContent {
		t.Fatalf("release hold = %d, %v: %s, want 204", status, err, answer)
	}

	full, fullToken := secondJobToken(ctx, t, env)

	mergeLock(t, env, ws, "lock", env.TokenA())
	empty := declareMergeAfterFence(t, env, ws)
	empty.put(t, env)
	mergeLock(t, env, ws, "unlock", env.TokenA())

	env.PassDestroyOfJob(ctx, t, full.job)
	mergeRun{env: env, ws: ws, base: empty.id}.register(t, full.job, fullToken.Token, "aws_instance.a")
	full.endsAsDestroy(t, "succeeded", "")
}

type tfeCurrentStateVersion struct {
	Data tfeCurrentStateVersionData `json:"data"`
}

type tfeCurrentStateVersionData struct {
	ID         string                      `json:"id"`
	Attributes tfeCurrentStateVersionAttrs `json:"attributes"`
}

type tfeCurrentStateVersionAttrs struct {
	Lineage string `json:"lineage"`
}

// declareMergeAfterFence declares a state version after a hold release has
// fenced the workspace with a new lineage and serial. It takes the lineage and
// the serial from the current state version and sets resources to empty.
func declareMergeAfterFence(t *testing.T, env *e2e.Env, ws string) mergeUpload {
	t.Helper()

	status, body, err := env.TFEStatus(t.Context(), env.TokenA(), http.MethodGet,
		"/api/v2/workspaces/"+ws+"/current-state-version", "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("read the current state version = %d, %v: %s", status, err, body)
	}
	var current tfeCurrentStateVersion
	if err = json.Unmarshal([]byte(body), &current); err != nil || current.Data.ID == "" {
		t.Fatalf("decode the current state version = %v: %s", err, body)
	}
	content := downloadStateVersion(t.Context(), t, env, current.Data.ID)
	var state struct {
		Serial  int    `json:"serial"`
		Lineage string `json:"lineage"`
	}
	if err = json.Unmarshal([]byte(content), &state); err != nil {
		t.Fatalf("decode the current state = %v", err)
	}
	if state.Lineage == "" {
		state.Lineage = current.Data.Attributes.Lineage
	}
	if state.Lineage == "" {
		t.Fatal("the current state has no lineage")
	}
	serial := state.Serial + 1
	empty := fmt.Sprintf(`{"version":4,"serial":%d,"lineage":%q,"outputs":{},"resources":[]}`,
		serial, state.Lineage)

	return declareMergeContent(t, env, ws, env.TokenA(), empty)
}

// stackDestroy is a state of a stack at the end of a destroy job and what the job shows.
type stackDestroy struct {
	name, deployment, state, reason string
}

// stackDestroys returns the ends of a destroy job of a stack.
func stackDestroys() []stackDestroy {
	urn := "urn:pulumi:" + exportOwn + "::" + exportProject + "::"
	stackURN := urn + "pulumi:pulumi:Stack::" + exportProject + "-" + exportOwn
	left := `{"urn":"` + urn + `a:b:C::left","custom":false,"type":"a:b:C","parent":"` + stackURN + `"}`

	return []stackDestroy{
		{
			"left", `"resources":[{"urn":"` + stackURN + `","custom":false,"type":"pulumi:pulumi:Stack"},` + left + `]`,
			"failed", "the destroy left 1 resource in the state",
		},
		{"empty", `"resources":[]`, "succeeded", ""},
		{
			"unfinished_create", `"resources":[],"pending_operations":[{"type":"creating","resource":` + left + `}]`,
			"failed", "the server cannot confirm the destroy: the state records a create that did not finish",
		},
	}
}

// destroyResultOfStack ends a destroy job of a stack that has the state of tc.
func destroyResultOfStack(t *testing.T, env *e2e.Env, tc *stackDestroy) {
	t.Helper()

	ctx := t.Context()
	run := openStackSession(t, env)

	status, body, err := env.APIStatus(
		ctx,
		http.MethodPost,
		"/api/stacks/"+e2e.Namespace+"/"+exportProject+"/"+exportOwn+"/import",
		`{"version":3,"deployment":{"manifest":{"time":"2026-01-01T00:00:00Z","magic":"","version":""},`+tc.deployment+`}}`,
	)
	if err != nil || status != http.StatusOK {
		t.Fatalf("import = %d %s, %v", status, body, err)
	}

	env.PassDestroyOfJob(ctx, t, run.job)
	run.endsAsDestroy(t, tc.state, tc.reason)
}

// endsAsDestroy ends each step with the exit code 0 and reports the success of the
// phase, and checks the state and the reason that the job then shows.
func (r *launched) endsAsDestroy(t *testing.T, state, reason string) {
	t.Helper()

	ctx := t.Context()

	r.endsTheSteps(ctx, t, r.launcher.Assignment.Steps)
	wantNoContent(t, "finish the destroy", func() (int, []byte) {
		return r.launcher.Post(
			ctx,
			t,
			protocol.PathSessionFinish,
			protocol.Finish{Succeeded: true, Message: "", ResourcesLeft: nil, LeaseLost: false, UnstoredState: nil},
		)
	})

	// These fixtures seed the state before the destroy. The job itself writes no version.
	if reason != "" {
		reason += ": "
	}

	reason += "no state was stored after the apply"

	r.env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "read the destroy job", Method: http.MethodGet,
		Path: jobPath(e2e.Namespace, r.job), Body: "", Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error {
			var doc struct {
				State  string `json:"state"`
				Reason string `json:"reason"`
			}

			if err := json.Unmarshal([]byte(body), &doc); err != nil || doc.State != state || doc.Reason != reason {
				return fmt.Errorf(
					"%w: %s, %q; want %s, %q: %w",
					errLauncherFlow,
					doc.State,
					doc.Reason,
					state,
					reason,
					err,
				)
			}

			return nil
		},
	})
}
