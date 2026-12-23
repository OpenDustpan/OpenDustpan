//go:build e2e

package e2e_test

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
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
[ -e main.tf ] || cp %[1]s/main.tf main.tf || exit 1
SSL_CERT_FILE=%[1]s/server.pem %[1]s/tofu-real "$@" > "%[2]s/$1" 2>&1
code=$?
cat "%[2]s/$1"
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

	if os.Geteuid() != 0 {
		t.Skip("the test needs user 0 to set the step user")
	}

	if _, err := exec.LookPath("setpriv"); err != nil {
		t.Skip("the test needs setpriv to drop the capabilities: " + err.Error())
	}

	if !onMemoryVolume() {
		t.Skip("the launcher needs " + memoryDir + " on tmpfs")
	}

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	fetcher := sharedFetcher(t)

	for _, version := range e2e.OpenTofu().Versions() {
		cli, err := fetcher.Install(t.Context(), e2e.OpenTofu(), version)
		if err != nil {
			t.Fatalf("install OpenTofu %s: %v", version, err)
		}

		for _, store := range stores {
			t.Run(version+"/"+string(store), func(t *testing.T) {
				t.Parallel()

				launcherOpenTofuPlan(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, cli, store), cli)
			})
		}
	}
}

// launcherOpenTofuPlan runs the plan phase of a job with the real OpenTofu and
// checks the output of each step. The launcher runs with a step user and only the
// capabilities that it needs.
func launcherOpenTofuPlan(t *testing.T, env *e2e.Env, cli e2e.Install) {
	t.Helper()

	config := fmt.Sprintf(runnerUnitConfig, env.Host(), e2e.Namespace, jobsUnit)
	c := claimAPhase(t, env)
	env.LogJobStepsOnFailure(t, e2e.Namespace, c.job, c.handoff)

	applyRunnerUnit(t, env, config)

	dirs := stepUserTree(t)

	copyForStep(t, filepath.Join(cli.Dir, "tofu"), filepath.Join(dirs.tools, "tofu-real"))
	copyForStep(t, env.CABundle(), filepath.Join(dirs.tools, "server.pem"))
	writeForStep(t, filepath.Join(dirs.tools, "main.tf"), strings.NewReader(config))
	writeShim(t, dirs.tools, fmt.Sprintf(realTofuShim, dirs.tools, dirs.out))

	if err := os.Chmod(filepath.Join(dirs.tools, "tofu"), executableMode); err != nil {
		t.Fatalf("chmod the shim: %v", err)
	}

	cmd, stderr := startStepUserCmd(t, env, dirs, c.handoff)
	if code := waitLauncher(t, cmd); code != int(launcher.ExitOK) {
		t.Fatalf("the launcher ended with %d, want 0:\n%s", code, stderr.String())
	}

	for step, want := range map[string]string{
		"init": "has been successfully initialized", "plan": "No changes.",
	} {
		out, err := fs.ReadFile(os.DirFS(dirs.out), step)
		if err != nil || !strings.Contains(string(out), want) {
			t.Fatalf("output of %s = %v:\n%s\nwant %q", step, err, out, want)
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

// copyForStep copies the file src to dst so that the step user can read and
// run it.
func copyForStep(t *testing.T, src, dst string) {
	t.Helper()

	in, err := os.Open(filepath.Clean(src))
	if err != nil {
		t.Fatalf("open %s: %v", src, err)
	}

	defer func() {
		if cerr := in.Close(); cerr != nil {
			t.Errorf("close %s: %v", src, cerr)
		}
	}()

	writeForStep(t, dst, in)
}

// writeForStep writes the content to the new file dst with the mode of an
// executable, so that the step user can read and run it.
func writeForStep(t *testing.T, dst string, content io.Reader) {
	t.Helper()

	out, err := os.OpenFile(filepath.Clean(dst), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("create %s: %v", dst, err)
	}

	_, err = io.Copy(out, content)
	if cerr := out.Close(); err == nil {
		err = cerr
	}

	if err == nil {
		err = os.Chmod(dst, executableMode)
	}

	if err != nil {
		t.Fatalf("write %s: %v", dst, err)
	}
}
