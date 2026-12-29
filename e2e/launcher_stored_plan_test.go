//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// planSHA256 finds the hash of the plan in a step log.
var planSHA256 = regexp.MustCompile(`\b[0-9a-f]{64}\b`)

// storedPlanShim runs the real OpenTofu CLI. A step "init" first writes the
// configuration, whose value is the text of the file "value": the two phases
// run on one commit, and the test gives each phase another configuration. It
// also asks the helper for the job token and waits until the test registered
// the apply claim of the job.
const storedPlanShim = `#!/bin/sh
sync=%SYNC%
if [ "$1" = init ]; then
  cat > main.tf <<END
resource "terraform_data" "release" { input = "$(cat "$sync/value")" }
output "release" { value = terraform_data.release.output }
END
  %HELPER% get "${DUSTPAN_SERVER_URL#*://}" > "$sync/own.tmp"
  mv "$sync/own.tmp" "$sync/own"
  while [ ! -e "$sync/claimed" ]; do sleep 0.1; done
fi
exec %TOFU% "$@"
`

// TestLauncherAppliesTheStoredPlan drives the real launcher binary and the real
// OpenTofu CLI through both phases of an apply job. The plan phase stores its
// plan. The apply phase runs in a new work directory, on a configuration with
// another value, and applies the plan of the plan phase and not that
// configuration.
func TestLauncherAppliesTheStoredPlan(t *testing.T) {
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

	cli := installOneVersion(t, e2e.OpenTofu())
	bin := buildLauncherBinary(t)
	helper := linkHelper(t, bin, t.TempDir())

	for _, store := range databasesUnderTest(t) {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store)
			sync := t.TempDir()
			shim := strings.NewReplacer(
				"%SYNC%", sync, "%HELPER%", helper, "%TOFU%", filepath.Join(cli.Dir, "tofu"),
			).Replace(storedPlanShim)

			appliesTheStoredPlan(t, env, bin, sync, shim)
		})
	}
}

// codeOfTheJob returns the files of the commit of a job. The program tofu of the test
// writes the configuration beside them.
func codeOfTheJob() map[string]string {
	return map[string]string{"README.md": "The code of the job.\n"}
}

// appliesTheStoredPlan runs both phases of one job and reads their logs.
func appliesTheStoredPlan(t *testing.T, env *e2e.Env, bin, sync, shim string) {
	t.Helper()

	ctx := t.Context()

	var (
		ws   string
		base mergeUpload
	)

	// The plan phase records the state version at its claim, so the workspace
	// gets its state before the runner polls.
	c, ok := claimAChange(t, env, func(id string) {
		env.AddApplyPhase(t.Context(), t, id)
		env.GiveJobCode(t.Context(), t, id, codeOfTheJob())

		ws, base = seedState(t, env)
	})
	if !ok {
		return
	}

	env.LogJobStepsOnFailure(t, e2e.Namespace, c.job, c.handoff)

	writeSync(t, sync, "value", "planned")

	cmd, stderr := startLauncherWith(t, env, bin, c.handoff, shim)
	mergeRun{env: env, ws: ws, base: base.id}.register(t, c.job, tokenOfTheStep(t, sync), "terraform_data.release")
	writeSync(t, sync, "claimed", "")

	if code := waitLauncher(t, cmd); code != int(launcher.ExitOK) {
		t.Fatalf("the launcher of the plan phase ended with %d, want 0:\n%s", code, stderr)
	}

	// The apply phase finds a configuration with another value.
	writeSync(t, sync, "value", "changed after the plan")

	work := pollFor(ctx, t, c, reconcileWait)
	env.KeepApplyClaim(ctx, t, c.job)

	code, applyErr := runLauncherWith(t, env, bin, c.runner.Handoff(ctx, t, work.Operation), shim)
	if code != int(launcher.ExitOK) {
		t.Fatalf("the launcher of the apply phase ended with %d, want 0:\n%s", code, applyErr)
	}

	var doc jobDoc

	status, body, err := env.APIStatus(ctx, http.MethodGet, jobPath(e2e.Namespace, c.job), "")
	if err != nil || status != http.StatusOK || json.Unmarshal([]byte(body), &doc) != nil || doc.State != "succeeded" {
		t.Fatalf("read the job = %d, %v: %s, want succeeded", status, err, body)
	}

	checkStoredPlanLogs(t, env, c.job)
}

// checkStoredPlanLogs checks that both phases name the same plan, and that the
// apply used it.
func checkStoredPlanLogs(t *testing.T, env *e2e.Env, job string) {
	t.Helper()

	ctx := t.Context()

	// Each read of a log stops the server, so the next read starts it first.
	read := func(step string) string {
		log := env.JobStepLog(ctx, t, e2e.Namespace, job, step)
		env.StartServer(ctx, t)

		return log
	}

	planned := read("plan")
	if !strings.Contains(planned, "uploaded plan-display: ") || strings.Contains(planned, "format_version") {
		t.Fatalf("log of plan = %q, want the readable plan stored and not shown", planned)
	}

	stored := planSHA256.FindString(planned)
	wrote := planSHA256.FindString(read("apply-init"))

	if stored == "" || stored != wrote {
		t.Fatalf("the plan phase stored %q and the apply phase wrote %q, want one SHA-256", stored, wrote)
	}

	log := read("apply")
	if !strings.Contains(log, "1 added") || !strings.Contains(log, `"planned"`) ||
		strings.Contains(log, "changed after") {
		t.Fatalf("log of apply = %q, want the value of the plan applied", log)
	}
}

// seedState stores the first state of the workspace and returns the ID of the
// workspace and the upload.
func seedState(t *testing.T, env *e2e.Env) (string, mergeUpload) {
	t.Helper()

	ws := env.WorkspaceIDByName(t.Context(), t, jobsUnit)
	mergeLock(t, env, ws, "lock", env.TokenA())

	base := declareMerge(t, env, ws, env.TokenA(), mergeState{serial: 1, resources: ""})
	base.put(t, env)
	mergeLock(t, env, ws, "unlock", env.TokenA())

	return ws, base
}

// pollFor polls with the runner of c until it gets the next phase of the job,
// at most limit.
func pollFor(ctx context.Context, t *testing.T, c claimed, limit time.Duration) *protocol.Work {
	t.Helper()

	end := time.NewTimer(limit)
	defer end.Stop()

	for {
		select {
		case <-end.C:
			t.Fatalf("the runner got no apply phase of the job %s in %s", c.job, limit)
		default:
		}

		if work := c.runner.Poll(ctx, t, pollWait); work != nil {
			if work.Job != c.job {
				t.Fatalf("poll = %+v, want the job %s", work, c.job)
			}

			return work
		}
	}
}

// tokenOfTheStep waits for the answer of the helper and returns its token.
func tokenOfTheStep(t *testing.T, sync string) string {
	t.Helper()

	var answer struct {
		Token string `json:"token"`
	}

	root, err := os.OpenRoot(sync)
	if err != nil {
		t.Fatalf("open the shared directory: %v", err)
	}

	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the shared directory: %v", closeErr)
		}
	}()

	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()

	end := time.NewTimer(launcherLimit)
	defer end.Stop()

	for {
		select {
		case <-end.C:
			t.Fatal("the step init did not ask the helper for a token")
		case <-tick.C:
		}

		data, err := root.ReadFile("own")
		if err != nil {
			continue
		}

		if err = json.Unmarshal(data, &answer); err != nil || answer.Token == "" {
			t.Fatal("the helper gave no token")
		}

		return answer.Token
	}
}

// writeSync writes text to the file name of the directory that the test shares
// with the shim.
func writeSync(t *testing.T, sync, name, text string) {
	t.Helper()

	if err := os.WriteFile(filepath.Join(sync, name), []byte(text), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}
