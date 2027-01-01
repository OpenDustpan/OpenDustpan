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
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/launcher"
)

// realPulumiShim starts the real Pulumi CLI for the two default steps of a job. It
// gives Pulumi the certificate of the test server and no credential. The step init
// exports the state of the stack, and the step plan runs a preview. The shim keeps the
// output in a file of the test, because a test with the server in its own process cannot
// read a stored log. The job starts as a workspace plan, so writePlan supplies the
// outputs of that plan while the real CLI exercises the stack credential.
const realPulumiShim = `#!/bin/sh
` + writePlan + `
[ -e Pulumi.yaml ] || cp "%[1]s/Pulumi.yaml" Pulumi.yaml || exit 1
export SSL_CERT_FILE="%[2]s" PULUMI_SKIP_UPDATE_CHECK=true PATH="%[3]s:$PATH"
if [ "$1" = init ]; then
  pulumi stack export --stack "%[5]s" --non-interactive > "%[4]s/$1" 2>&1
else
  pulumi preview --stack "%[5]s" --non-interactive > "%[4]s/$1" 2>&1
fi
code=$?
cat "%[4]s/$1"
exit $code
`

// TestLauncherPulumiPreview runs the real Pulumi CLI in a job on a runner. The CLI gets
// the address of the server and its credential from the launcher only: no variable and no
// file of the test holds a token. The server refuses both commands without the job token.
func TestLauncherPulumiPreview(t *testing.T) {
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
	cli := installShareCLI(t, sharedFetcher(t), e2e.Pulumi(), e2e.Pulumi().Single())

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			launcherPulumiPreview(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store), cli, bin)
		})
	}
}

// launcherPulumiPreview runs the plan phase of a job of a stack with the real Pulumi CLI
// and checks the output of each step.
func launcherPulumiPreview(t *testing.T, env *e2e.Env, cli e2e.Install, bin string) {
	t.Helper()

	ctx := t.Context()

	env.SeedStarter(ctx, t, access.RoleNamespaceAdmin)

	stack := e2e.Namespace + "/" + exportProject + "/" + exportOwn
	createStack(ctx, t, env, stack)

	started := startExportJob(ctx, t, env)
	fake := env.JoinFakeRunner(ctx, t, e2e.Namespace, started.pool, "builder-1")

	work := fake.Poll(ctx, t, pollWait)
	if work == nil || work.Job != started.job {
		t.Fatalf("poll = %+v, want the phase of the job %s", work, started.job)
	}

	handoff := fake.Handoff(ctx, t, work.Operation)
	env.LogJobStepsOnFailure(t, e2e.Namespace, started.job, handoff)

	code, out := t.TempDir(), t.TempDir()
	writeFileIn(t, filepath.Join(code, "Pulumi.yaml"),
		"name: "+exportProject+"\nruntime: yaml\noutputs:\n  greeting: hello from the runner\n")

	shim := fmt.Sprintf(realPulumiShim, code, env.CABundle(), cli.Dir, out, stack)
	exit, stderr := runLauncherWith(t, env, bin, handoff, shim)

	for step, want := range map[string]string{"init": `"version": 3`, "plan": "hello from the runner"} {
		text, err := fs.ReadFile(os.DirFS(out), step)
		if err != nil || !strings.Contains(string(text), want) {
			t.Errorf("output of %s = %v:\n%s\nwant %q", step, err, text, want)
		}
	}

	if exit != int(launcher.ExitOK) {
		t.Fatalf("the launcher ended with %d, want 0:\n%s", exit, stderr)
	}

	readsThePhase(t, env, started.job)
}
