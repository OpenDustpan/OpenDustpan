//go:build e2e

package e2e_test

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/launcher"
)

// destroyShim runs the real OpenTofu CLI. A step "init" first copies the configuration
// with the key of the state, because it names the server of the test. It also asks the helper for
// the job token and waits until the test registered the apply claim of the job. The step
// "plan" plans a destroy. A step gets no variable of the launcher, so the program sets the
// certificate of the test server. It also gives OpenTofu the token of a person, because
// the server does not let a job token make the first reads of OpenTofu yet. A person cannot
// write the state while the job holds the workspace, so the workspace has the state after
// the destroy from the start, and the plan of the destroy changes nothing.
const destroyShim = `#!/bin/sh
sync=%SYNC%
export SSL_CERT_FILE=%CA% TF_CLI_CONFIG_FILE=$sync/tofurc
case "$1" in
init)
  cp "$sync/config" main.tf
  %HELPER% get "${DUSTPAN_SERVER_URL#*://}" > "$sync/own.tmp"
  mv "$sync/own.tmp" "$sync/own"
  while [ ! -e "$sync/claimed" ]; do sleep 0.1; done
  ;;
plan)
  shift
  exec %TOFU% plan -destroy -target=terraform_data.first "$@"
  ;;
esac
exec %TOFU% "$@"
`

// encryptedDestroy is a destroy of the resource "first" in a workspace whose state the
// client encrypted.
type encryptedDestroy struct {
	name string
	// resources are the resources of the configuration.
	resources string
	// local is true for a configuration that does not use the state of the workspace.
	local         bool
	state, reason string
}

// config returns the configuration of the destroy, with its state on host, or with a
// local state for no host.
func (d *encryptedDestroy) config(host string) string {
	cloud := ""
	if host != "" {
		cloud = fmt.Sprintf(
			"  cloud {\n    hostname     = %q\n    organization = %q\n    workspaces { name = %q }\n  }\n",
			host,
			e2e.Namespace,
			jobsUnit,
		)
	}

	return "terraform {\n" + cloud + importEncryptionBlock() + "}\n\n" + d.resources
}

// encryptedDestroys returns a destroy that leaves nothing, one that leaves a resource,
// and one whose configuration finds an empty local state in place of the workspace.
func encryptedDestroys() []encryptedDestroy {
	const first, second = "resource \"terraform_data\" \"first\" {}\n", "resource \"terraform_data\" \"second\" {}\n"

	return []encryptedDestroy{
		{
			"full", first, false, "succeeded",
			"the runner counted 0 resources in the state, because the client encrypted it",
		},
		{
			"partial", first + second, false, "failed",
			"the destroy left 1 resource in the state. The runner counted, because the client encrypted the state",
		},
		{
			"another_state", first, true, "failed",
			"the server cannot confirm the destroy: the runner counted another state, not the current state",
		},
	}
}

// TestLauncherCountsAnEncryptedState drives the real launcher binary and the real
// OpenTofu CLI through a destroy of a workspace whose state the client encrypted. The
// server cannot read that state, so the count of the runner decides the end of the job.
func TestLauncherCountsAnEncryptedState(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skip("the launcher runs steps on Linux only")
	}

	if !onMemoryVolume() {
		t.Skip("the launcher needs " + memoryDir + " on tmpfs")
	}

	if !e2e.UseBinaryServer() {
		t.Skip("needs E2E_SERVER=binary: the worker of the server binary dispatches the apply phase")
	}

	tofu := filepath.Join(installOneVersion(t, e2e.OpenTofu()).Dir, "tofu")
	bin := buildLauncherBinary(t)
	helper := linkHelper(t, bin, t.TempDir())

	for _, tc := range encryptedDestroys() {
		content := encryptedState(t, tofu, tc.config(""))

		for _, store := range databasesUnderTest(t) {
			t.Run(string(store)+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				sync := t.TempDir()
				env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store)
				shim := strings.NewReplacer(
					"%SYNC%", sync, "%HELPER%", helper, "%TOFU%", tofu, "%CA%", env.CABundle(),
				).Replace(destroyShim)

				host := env.Host()
				if tc.local {
					host = ""
				}

				writeSync(t, sync, "config", tc.config(host))
				writeSync(t, sync, "tofurc", fmt.Sprintf("credentials %q { token = %q }\n", env.Host(), env.TokenA()))

				job, ran := destroysWithLauncher(t, env, launcherFiles{bin: bin, sync: sync, shim: shim}, content)
				if ran {
					wantJobEnd(t, env, job, tc.state, tc.reason)
				}
			})
		}
	}
}

// launcherFiles are the launcher binary, the directory that the test shares with the
// program tofu, and the text of that program.
type launcherFiles struct {
	bin, sync, shim string
}

// destroysWithLauncher runs both phases of a destroy job on a workspace with the state
// content, and returns the ID of the job. It returns false when the server
// refused the job.
func destroysWithLauncher(t *testing.T, env *e2e.Env, files launcherFiles, content string) (string, bool) {
	t.Helper()

	ctx := t.Context()

	var (
		ws   string
		base mergeUpload
	)

	c, ok := claimAChange(t, env, func(id string) {
		env.AddDestroyPhase(t.Context(), t, id)
		env.GiveJobCode(t.Context(), t, id, codeOfTheJob())

		ws = env.WorkspaceIDByName(t.Context(), t, jobsUnit)
		mergeLock(t, env, ws, "lock", env.TokenA())
		base = declareMergeContent(t, env, ws, env.TokenA(), content)
		base.put(t, env)
		mergeLock(t, env, ws, "unlock", env.TokenA())
	})
	if !ok {
		return "", false
	}

	env.LogJobStepsOnFailure(t, e2e.Namespace, c.job, c.handoff)

	cmd, stderr := startLauncherWith(t, env, files.bin, c.handoff, files.shim)
	mergeRun{env: env, ws: ws, base: base.id}.register(t, c.job, tokenOfTheStep(t, files.sync), "terraform_data.first")
	writeSync(t, files.sync, "claimed", "")

	if code := waitLauncher(t, cmd); code != int(launcher.ExitOK) {
		t.Fatalf("the launcher of the plan phase ended with %d, want 0:\n%s", code, stderr)
	}

	work := pollFor(ctx, t, c, reconcileWait)
	env.KeepApplyClaim(ctx, t, c.job)

	code, applyErr := runLauncherWith(t, env, files.bin, c.runner.Handoff(ctx, t, work.Operation), files.shim)
	if code != int(launcher.ExitOK) {
		t.Fatalf("the launcher of the apply phase ended with %d, want 0:\n%s", code, applyErr)
	}

	return c.job, true
}

// encryptedState returns the encrypted state after an apply of config and a destroy of the
// resource "first".
func encryptedState(t *testing.T, tofu, config string) string {
	t.Helper()

	dir := t.TempDir()
	writeSync(t, dir, "main.tf", config)

	for _, args := range [][]string{
		{"init", "-input=false"},
		{"apply", "-auto-approve", "-input=false"},
		{"destroy", "-auto-approve", "-input=false", "-target=terraform_data.first"},
	} {
		cmd := process(tofu, args, []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir})
		cmd.Dir = dir

		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("tofu %s: %v\n%s", args[0], err, out)
		}
	}

	content, err := fs.ReadFile(os.DirFS(dir), "terraform.tfstate")
	if err != nil {
		t.Fatalf("read the state: %v", err)
	}

	if !strings.Contains(string(content), "encrypted_data") {
		t.Fatal("the state is not encrypted")
	}

	return string(content)
}

// wantJobEnd reads the job id and checks its state and its reason.
func wantJobEnd(t *testing.T, env *e2e.Env, id, state, reason string) {
	t.Helper()

	var doc struct {
		State  string `json:"state"`
		Reason string `json:"reason"`
	}

	status, body, err := env.APIStatus(t.Context(), http.MethodGet, jobPath(e2e.Namespace, id), "")
	if err != nil || status != http.StatusOK || json.Unmarshal([]byte(body), &doc) != nil {
		t.Fatalf("read the job = %d, %v: %s", status, err, body)
	}

	if doc.State != state || doc.Reason != reason {
		t.Fatalf("job = %s, %q; want %s, %q", doc.State, doc.Reason, state, reason)
	}
}
