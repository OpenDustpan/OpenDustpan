//go:build e2e

package e2e_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// TestJobTokenAppliesWithOpenTofu runs each supported OpenTofu release with nothing
// but the token of a job, with a cloud block and with the remote backend. The plan
// phase runs init and plan. The apply phase runs init, plan, apply and the reads of
// the state. The server refuses none of the requests of the CLI, so a route that a
// run needs and that a job token cannot call fails this test.
func TestJobTokenAppliesWithOpenTofu(t *testing.T) {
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
			for _, backend := range []string{"cloud", "remote"} {
				t.Run(version+"/"+string(store)+"/"+backend, func(t *testing.T) {
					t.Parallel()

					env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store)
					jobTokenAppliesWithOpenTofu(t, env, tofu, backend)
				})
			}
		}
	}
}

// jobTokenAppliesWithOpenTofu runs both phases of one job.
func jobTokenAppliesWithOpenTofu(t *testing.T, env *e2e.Env, tofu e2e.Install, backend string) {
	t.Helper()

	run, issued := jobTokenOfAJob(t, env)

	makeDir := env.TofuDirOfWorkspace
	if backend == "remote" {
		makeDir = env.TofuRemoteDirOfWorkspace
	}

	runAll := func(phase string, commands [][]string) {
		t.Helper()

		dir := makeDir(t, issued.Token, jobsUnit)

		for _, args := range commands {
			result, err := env.RunTofuIn(t.Context(), tofu, dir, args...)
			if err != nil || result.ExitCode != 0 {
				t.Fatalf(
					"%s: tofu %s with the job token = %d, %v:\n%s",
					phase,
					strings.Join(args, " "),
					result.ExitCode,
					err,
					result.Stdout+result.Stderr,
				)
			}
		}
	}

	first, plan := []string{"init", "-input=false"}, []string{"plan", "-input=false"}

	runAll("plan phase", [][]string{first, plan})
	env.PassApplyOfJob(t.Context(), t, run.job)
	runAll("apply phase", [][]string{
		first, plan, {"apply", "-auto-approve", "-input=false"}, {"output", "-json"}, {"state", "list"}, {"show"},
	})

	checkNoRefusedTofuRequest(t, env)
}

// checkNoRefusedTofuRequest fails for each request of OpenTofu that the server
// refused, and logs the routes that the CLI called.
func checkNoRefusedTofuRequest(t *testing.T, env *e2e.Env) {
	t.Helper()

	var routes []string

	entries := env.Recorder.Entries()
	for i := range entries {
		entry := &entries[i]
		if !strings.Contains(entry.UserAgent, "OpenTofu") && !strings.Contains(entry.UserAgent, "go-tfe") {
			continue
		}

		// The rest of the path of an upload is a credential, so the log does not have it.
		path, _, upload := strings.Cut(entry.Path, "state-uploads/")
		if upload {
			path += "state-uploads/"
		}

		routes = append(routes, entry.Method+" "+path)

		if entry.Status == http.StatusUnauthorized || entry.Status == http.StatusForbidden {
			t.Errorf("%s %s = %d, want no refusal: %s", entry.Method, path, entry.Status, entry.ResponseBody)
		}
	}

	if len(routes) == 0 {
		t.Fatal("the recorder has no request of OpenTofu")
	}

	slices.Sort(routes)
	t.Logf("routes of the run:\n%s", strings.Join(slices.Compact(routes), "\n"))
}
