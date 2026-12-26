//go:build e2e

package e2e_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/launcher"
)

// realTofuShim puts the code of the unit into the empty checkout and starts
// the real OpenTofu CLI. It gives OpenTofu the certificate of the test server
// and no credential. It also keeps the output in a file of the test, because a
// test with the server in its own process cannot read a stored log.
const realTofuShim = `#!/bin/sh
[ -e main.tf ] || cp "%[1]s/main.tf" main.tf || exit 1
SSL_CERT_FILE="%[2]s" "%[3]s" "$@" > "%[4]s/$1" 2>&1
code=$?
cat "%[4]s/$1"
exit $code
`

// runnerUnitConfig is the code of the unit. Its one resource belongs to the
// provider that OpenTofu contains, so OpenTofu downloads nothing.
const runnerUnitConfig = `terraform {
  cloud {
    hostname     = %q
    organization = %q
    workspaces {
      name = %q
    }
  }
}

resource "terraform_data" "greeting" {
  input = "hello from the runner"
}
`

// TestLauncherOpenTofuPlan runs tofu init and tofu plan of each supported
// OpenTofu in a job on a runner. OpenTofu gets the address of the credentials
// helper from the launcher only: no variable and no file of the test holds a
// token. The test applies the unit before the plan. So the plan finds no change
// only when it reads the state from the server, and the server refuses that read
// without the job token of the helper.
func TestLauncherOpenTofuPlan(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skip("the launcher runs steps on Linux only")
	}

	if !onMemoryVolume() {
		t.Skip("the launcher needs " + memoryDir + " on tmpfs")
	}

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	bin := buildLauncherBinary(t)
	fetcher := sharedFetcher(t)

	for _, version := range e2e.OpenTofu().Versions() {
		cli, err := fetcher.Install(t.Context(), e2e.OpenTofu(), version)
		if err != nil {
			t.Fatalf("install OpenTofu %s: %v", version, err)
		}

		for _, store := range stores {
			t.Run(version+"/"+string(store), func(t *testing.T) {
				t.Parallel()

				launcherOpenTofuPlan(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, cli, store), cli, bin)
			})
		}
	}
}

// launcherOpenTofuPlan runs the plan phase of a job with the real OpenTofu and
// checks the output of each step.
func launcherOpenTofuPlan(t *testing.T, env *e2e.Env, cli e2e.Install, bin string) {
	t.Helper()

	config := fmt.Sprintf(runnerUnitConfig, env.Host(), e2e.Namespace, jobsUnit)
	// The server keeps the state version of the unit at the claim and refuses a plan
	// of another version, so the test applies the unit before the claim.
	c := claimAPhaseOf(t, env, func(string) { applyRunnerUnit(t, env, config) })
	env.LogJobStepsOnFailure(t, e2e.Namespace, c.job, c.handoff)

	code, out := t.TempDir(), t.TempDir()
	writeImportConfig(t, code, config)

	shim := fmt.Sprintf(realTofuShim, code, env.CABundle(), filepath.Join(cli.Dir, "tofu"), out)
	if exit, stderr := runLauncherWith(t, env, bin, c.handoff, shim); exit != int(launcher.ExitOK) {
		t.Fatalf("the launcher ended with %d, want 0:\n%s", exit, stderr)
	}

	for step, want := range map[string]string{
		"init": "has been successfully initialized", "plan": "No changes.",
	} {
		text, err := fs.ReadFile(os.DirFS(out), step)
		if err != nil || !strings.Contains(string(text), want) {
			t.Fatalf("output of %s = %v:\n%s\nwant %q", step, err, text, want)
		}
	}

	readsThePhase(t, env, c.job)
}

// applyRunnerUnit applies the code of the unit with the CLI of a person, so that
// the server holds a state with one resource.
func applyRunnerUnit(t *testing.T, env *e2e.Env, config string) {
	t.Helper()

	dir := t.TempDir()
	writeImportConfig(t, dir, config)

	env.StepIn(t.Context(), t, dir, step("runner plan: init", nil, "init", "-input=false", "-no-color"))
	env.StepIn(t.Context(), t, dir,
		step("runner plan: apply", nil, "apply", "-input=false", "-auto-approve", "-no-color"))
}
