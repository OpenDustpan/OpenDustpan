//go:build e2e

package e2e_test

import (
	"context"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// TestJobTokenRunsOpenTofu proves, for each version of the matrix and on each
// store, that OpenTofu with a cloud block initializes and plans with the job token
// of a plan phase as its only credential. It then proves that the same token
// reads no other organization, lists no workspaces and cannot apply.
func TestJobTokenRunsOpenTofu(t *testing.T) {
	t.Parallel()

	fetcher := sharedFetcher(t)

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	for _, version := range e2e.OpenTofu().Versions() {
		tofu, err := fetcher.Install(installCtx, e2e.OpenTofu(), version)
		if err != nil {
			t.Fatalf("install OpenTofu %s: %v", version, err)
		}

		for _, store := range stores {
			t.Run(version+"/"+string(store), func(t *testing.T) {
				t.Parallel()

				jobTokenRunsOpenTofu(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store), tofu)
			})
		}
	}
}

// jobTokenRunsOpenTofu runs the CLI with the job token of the first step of a job.
func jobTokenRunsOpenTofu(t *testing.T, env *e2e.Env, tofu e2e.Install) {
	t.Helper()

	ctx := t.Context()
	_, issued := jobTokenOfAJob(t, env)
	dir := env.TofuDirOfWorkspace(t, issued.Token, jobsUnit)

	for _, args := range [][]string{{"init", "-input=false"}, {"plan", "-input=false"}} {
		result, err := env.RunTofuIn(ctx, tofu, dir, args...)
		if err != nil || result.ExitCode != 0 {
			t.Fatalf("tofu %s with the job token = %d, %v:\n%s", args[0], result.ExitCode, err, result.Stdout+result.Stderr)
		}
	}

	result, err := env.RunTofuIn(ctx, tofu, dir, "apply", "-auto-approve", "-input=false")
	if err != nil || result.ExitCode == 0 {
		t.Fatalf("tofu apply with the token of a plan phase = %d, %v, want a failure:\n%s", result.ExitCode, err, result.Stdout+result.Stderr)
	}

	for _, path := range []string{
		"/api/v2/organizations/another-namespace/entitlement-set",
		"/api/v2/organizations/" + e2e.Namespace + "/workspaces",
	} {
		status, body, err := env.TFEStatus(ctx, issued.Token, http.MethodGet, path, "")
		if err != nil || status != http.StatusNotFound {
			t.Errorf("GET %s with the job token = %d, %v, want 404: %s", path, status, err, body)
		}
	}
}
