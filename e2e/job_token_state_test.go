//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/audit"
)

// TestJobTokenState proves with the real OpenTofu CLI that the job token of a
// job reaches the state of the unit of the job and no other unit. The token
// comes from the credentials path of a launcher session, and the CLI sends it
// as the password of the http backend.
func TestJobTokenState(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skipf("the OpenTofu suite needs Linux, not %s", runtime.GOOS)
	}

	tool := e2e.OpenTofu()
	fetcher := sharedFetcher(t)

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, label := range tool.Versions() {
		t.Run(label, func(t *testing.T) {
			t.Parallel()

			installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
			defer cancel()

			cli, err := fetcher.Install(installCtx, tool, label)
			if err != nil {
				t.Fatalf("install %s %s: %v", tool.Name, label, err)
			}

			for _, db := range databases {
				t.Run(string(db), func(t *testing.T) {
					t.Parallel()

					jobTokenState(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, cli, db))
				})
			}
		})
	}
}

// jobTokenState runs the CLI against the unit of the job and against another
// unit, both with the job token.
func jobTokenState(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()
	run, issued := jobTokenOfAJob(t, env)

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "create the other workspace", Method: http.MethodPost,
		Path: "/api/v2/organizations/" + e2e.Namespace + "/workspaces",
		Body: `{"data":{"type":"workspaces","attributes":{"name":"` + otherUnit + `"}}}`,
		Want: http.StatusCreated, Scheme: "", Check: nil,
	})

	backendEnv := []string{"TF_HTTP_USERNAME=job", "TF_HTTP_PASSWORD=" + issued.Token}

	// The unit of the job: init configures the backend and reads its state.
	writeTofuHTTPConfig(t, env.ProjectDir(), env.URL+"/tofu/state/"+e2e.Namespace+"/"+jobsUnit)

	env.Step(ctx, t, e2e.StepSpec{
		Check: checkTofuHTTPInit(), Name: "init on the unit of the job",
		Args: []string{"init", "-input=false", "-no-color"},
		Env:  backendEnv, Stdin: "", Fail: false, Redact: false,
	})

	env.Step(ctx, t, e2e.StepSpec{
		Check: nil, Name: "state pull on the unit of the job", Args: []string{"state", "pull"},
		Env: backendEnv, Stdin: "", Fail: false, Redact: false,
	})

	jobTokenLockedApply(t, env, run.job, backendEnv)

	// Another unit: the same token gets 403 and the CLI fails.
	writeTofuHTTPConfig(t, env.ProjectDir(), env.URL+"/tofu/state/"+e2e.Namespace+"/"+otherUnit)

	env.Step(ctx, t, e2e.StepSpec{
		Check: func(r e2e.Result) error {
			if strings.Contains(r.Stdout+r.Stderr, issued.Token) {
				return fmt.Errorf("%w: the output holds the job token", errUnexpected)
			}

			return nil
		},
		Name: "init on another unit", Args: []string{"init", "-input=false", "-reconfigure", "-no-color"},
		Env: backendEnv, Stdin: "", Fail: true, Redact: false,
	})

	jobTokenForeignLock(t, env, issued.Token, run.job)
}

// jobTokenLockedApply applies on the unit of the job with its job token: the
// CLI locks, writes and unlocks. Then the job holds the lock, and the CLI with
// the token of a second job of the same person can neither apply nor
// force-unlock with the lock ID that the first refusal names. At the end the
// job ends its own lock.
func jobTokenLockedApply(t *testing.T, env *e2e.Env, jobID string, backendEnv []string) {
	t.Helper()

	ctx := t.Context()
	env.PassApplyOfJob(ctx, t, jobID)

	apply := []string{"apply", "-input=false", "-auto-approve", "-no-color"}

	env.Step(ctx, t, e2e.StepSpec{
		Check: checkTofuHTTPApply(), Name: "apply with the job token", Args: apply,
		Env: backendEnv, Stdin: "", Fail: false, Redact: false,
	})

	second, other := secondJobToken(ctx, t, env)
	env.PassApplyOfJob(ctx, t, second.job)

	otherEnv := []string{"TF_HTTP_USERNAME=job", "TF_HTTP_PASSWORD=" + other.Token}
	path := "/tofu/state/" + e2e.Namespace + "/" + jobsUnit
	token := strings.TrimPrefix(backendEnv[1], "TF_HTTP_PASSWORD=")

	status, body, err := env.TFEStatus(ctx, token, "LOCK", path, tofuHTTPLockInfo())
	if err != nil || status != http.StatusOK {
		t.Fatalf("LOCK by the job = %d %s, %v", status, body, err)
	}

	env.Step(ctx, t, e2e.StepSpec{
		Check: checkTofuHTTPLockConflict(), Name: "apply with the token of another job", Args: apply,
		Env: otherEnv, Stdin: "", Fail: true, Redact: false,
	})

	env.Step(ctx, t, e2e.StepSpec{
		Check: func(r e2e.Result) error {
			if !strings.Contains(r.Stderr, "403") {
				return fmt.Errorf("%w: the force-unlock shows no 403: %s", errUnexpected, r.Stderr)
			}

			return nil
		},
		Name: "force-unlock with the token of another job",
		Args: []string{"force-unlock", "-force", "e2e-lock-1"},
		Env:  otherEnv, Stdin: "", Fail: true, Redact: false,
	})

	status, body, err = env.TFEStatus(ctx, token, "UNLOCK", path, tofuHTTPLockInfo())
	if err != nil || status != http.StatusOK {
		t.Fatalf("UNLOCK by the job = %d %s, %v", status, body, err)
	}
}

// jobTokenForeignLock proves that a job does not end a lock of another person,
// which names no job. Principal B holds the lock of the unit. The CLI with the
// job token sends a force-unlock through the HTTP backend, and fails. The same
// request to the TFE-compatible API fails too. Then principal B ends the lock, so
// the lock stayed. The text of the CLI is in the guide.
func jobTokenForeignLock(t *testing.T, env *e2e.Env, token, jobID string) {
	t.Helper()

	ctx := t.Context()
	path := "/tofu/state/" + e2e.Namespace + "/" + jobsUnit

	status, body, err := env.TFEStatusB(ctx, "LOCK", path, tofuHTTPForceLock)
	if err != nil || status != http.StatusOK {
		t.Fatalf("LOCK by principal B = %d %s, %v", status, body, err)
	}

	backendEnv := []string{"TF_HTTP_USERNAME=job", "TF_HTTP_PASSWORD=" + token}

	writeTofuHTTPConfig(t, env.ProjectDir(), env.URL+path)

	env.Step(ctx, t, e2e.StepSpec{
		Check: nil, Name: "init for the lock of another person",
		Args: []string{"init", "-input=false", "-reconfigure", "-no-color"},
		Env:  backendEnv, Stdin: "", Fail: false, Redact: false,
	})
	env.Step(ctx, t, e2e.StepSpec{
		Check: failsWith("403"), Name: "force-unlock the lock of another person",
		Args: []string{"force-unlock", "-force", "-no-color", "e2e-lock-2"},
		Env:  backendEnv, Stdin: "", Fail: true, Redact: false,
	})

	// The CLI cannot read the organization with a job token, so it does not reach
	// this route with a cloud block. The request goes to the API directly.
	checkJobForceRoute(t, env, token, jobID)

	status, body, err = env.TFEStatusB(ctx, "UNLOCK", path, tofuHTTPForceLock)
	if err != nil || status != http.StatusOK {
		t.Fatalf("UNLOCK by principal B = %d %s, %v", status, body, err)
	}
}

// checkJobForceRoute checks that the route list refuses a TFE force-unlock
// before the phase rule, and records the job and the pattern of the route.
func checkJobForceRoute(t *testing.T, env *e2e.Env, token, jobID string) {
	t.Helper()

	ctx := t.Context()
	id := jobsWorkspaceID(ctx, t, env)
	route := "POST " + forceUnlockPath("{id}")

	status, body, err := env.TFEStatus(ctx, token, http.MethodPost, forceUnlockPath(id), "")
	if err != nil || status != http.StatusForbidden {
		t.Fatalf("TFE force-unlock by the job = %d, %v; want 403", status, err)
	}

	type refusal struct {
		Code   string `json:"code"`
		Detail string `json:"detail"`
	}

	var doc struct {
		Errors []refusal `json:"errors"`
	}

	err = json.Unmarshal([]byte(body), &doc)
	if err != nil || len(doc.Errors) != 1 || doc.Errors[0].Code != "access.denied" {
		t.Fatalf("force-unlock refusal = %s, %v; want one access.denied error", body, err)
	}

	for _, want := range []string{route, "docs/guides/job-token-routes.md", "outside the job with your own access token"} {
		if !strings.Contains(doc.Errors[0].Detail, want) {
			t.Errorf("force-unlock refusal = %q, want %q", doc.Errors[0].Detail, want)
		}
	}

	checkForceRouteAudit(t, env, jobID, route)
}

// checkForceRouteAudit requires one denied entry for this job and route.
func checkForceRouteAudit(t *testing.T, env *e2e.Env, jobID, route string) {
	t.Helper()

	denied := 0
	entries := readAuditEntries(t.Context(), t, env, e2e.Namespace)
	for i := range entries {
		e := &entries[i]
		if e.JobID == jobID && e.Action == "caller:use-route" && e.Outcome == string(audit.OutcomeDenied) &&
			strings.HasSuffix(e.Reason, " on "+route) {
			denied++
		}
	}

	if denied != 1 {
		t.Errorf("denials of %s for job %s = %d, want one", route, jobID, denied)
	}
}

// failsWith checks that the CLI shows want on its error output.
func failsWith(want string) func(e2e.Result) error {
	return func(r e2e.Result) error {
		if !strings.Contains(r.Stderr, want) {
			return fmt.Errorf("%w: the error output lacks %q: %s", errUnexpected, want, r.Stderr)
		}

		return nil
	}
}

// jobsWorkspaceID returns the ID of the workspace of the job.
func jobsWorkspaceID(ctx context.Context, t *testing.T, env *e2e.Env) string {
	t.Helper()

	status, body, err := env.TFEStatusB(
		ctx, http.MethodGet, "/api/v2/organizations/"+e2e.Namespace+"/workspaces/"+jobsUnit, "",
	)
	if err != nil || status != http.StatusOK {
		t.Fatalf("read the workspace of the job = %d %s, %v", status, body, err)
	}

	var doc struct {
		Data map[string]any `json:"data"`
	}

	if err = json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("read the workspace of the job from %s: %v", body, err)
	}

	id, ok := doc.Data["id"].(string)
	if !ok || id == "" {
		t.Fatalf("the workspace of the job has no ID: %s", body)
	}

	return id
}
