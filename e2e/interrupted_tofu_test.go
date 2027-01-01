//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestInterruptedTofuApply uses a real HTTP backend and OpenTofu process.
// The recovery fixture simulates the runner, launcher and apply assignment.
func TestInterruptedTofuApply(t *testing.T) {
	t.Parallel()
	tool := e2e.OpenTofu()
	cli := installCLI(t, tool, tool.Single())
	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			interruptedTofuApply(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, cli, store))
		})
	}
}

func interruptedTofuApply(t *testing.T, env *e2e.Env) {
	t.Helper()
	ctx := t.Context()
	s := newUnstoredRecovery(t, env)
	run, issued := jobTokenOfAJob(t, env)
	s.run = run
	s.start(issued)
	address := env.URL + "/tofu/state/" + e2e.Namespace + "/" + jobsUnit
	writeTofuHTTPConfig(t, env.ProjectDir(), address)
	marker := filepath.Join(env.ProjectDir(), "changed")
	const resource = `resource "terraform_data" "change" {
  provisioner "local-exec" {
    interpreter = ["mkdir"]
    command = "changed"
  }
  provisioner "local-exec" {
    interpreter = ["sleep"]
    command = "90"
  }
}
`
	file := filepath.Join(env.ProjectDir(), "change.tf")
	if err := os.WriteFile(file, []byte(resource), 0o600); err != nil {
		t.Fatal(err)
	}
	init := step("init", checkTofuHTTPInit(), "init", "-input=false", "-no-color")
	init.Env = []string{"TF_HTTP_USERNAME=dustpan", "TF_HTTP_PASSWORD=" + issued.Token}
	env.Step(ctx, t, init)
	wantNoContent(t, "begin the change", func() (int, []byte) {
		return run.launcher.Post(ctx, t, pathOf(protocol.PathSessionStepBegin, s.step, 0), nil)
	})
	args := []string{"apply", "-input=false", "-auto-approve", "-no-color"}
	killed := env.KillAtMarker(
		ctx,
		t,
		e2e.KillSpec{Name: "kill after mkdir", Args: args, Env: init.Env, Marker: marker},
	)
	if killed.ExitCode != -1 {
		t.Fatalf("apply exit = %d, want signal", killed.ExitCode)
	}
	steps := run.launcher.Assignment.Steps
	if len(steps) < 2 {
		t.Fatal("need two steps")
	}
	status, _ := run.launcher.Post(ctx, t, pathOf(protocol.PathSessionStepBegin, steps[1].Name, 0), nil)
	if status != http.StatusConflict {
		t.Fatalf("second step = %d, want 409", status)
	}
	// Simulate cleanup by the lock owner. The duplicate apply must fail
	// on the change hold even after the ordinary tool lock is gone.
	mergeLock(t, env, s.ws, "unlock", issued.Token)
	wantNoContent(t, "report interruption", func() (int, []byte) {
		return run.launcher.Post(ctx, t, protocol.PathSessionFinish, protocol.Finish{
			Succeeded: false, Message: "interrupted", ResourcesLeft: nil, LeaseLost: false, UnstoredState: nil,
		})
	})
	checkInterruptedJob(t, env, run.job)
	recoverInterruptedTofu(t, s, args, marker, file)
}

func checkInterruptedJob(t *testing.T, env *e2e.Env, id string) {
	t.Helper()
	type opening struct {
		Reason string `json:"reason"`
	}
	var doc struct {
		State      string  `json:"state"`
		ChangeHold opening `json:"changeHold"`
	}
	status, body, err := env.APIStatus(t.Context(), http.MethodGet, jobPath(e2e.Namespace, id), "")
	if err != nil || status != http.StatusOK || json.Unmarshal([]byte(body), &doc) != nil ||
		doc.State != "failed" || doc.ChangeHold.Reason != "step-not-ended" {
		t.Fatalf("read interrupted job = %d, %v, state %q, hold %q", status, err, doc.State, doc.ChangeHold.Reason)
	}
}

func recoverInterruptedTofu(t *testing.T, s *unstoredRecoveryScenario, args []string, marker, file string) {
	t.Helper()
	ctx, env := t.Context(), s.env
	retry := failStep("refuse duplicate apply", checkTofuHTTPLockConflict(), args...)
	retry.Env = []string{"TF_HTTP_USERNAME=dustpan", "TF_HTTP_PASSWORD=" + env.TokenA()}
	refused := env.Step(ctx, t, retry)
	if !strings.Contains(refused.Stderr, "change hold") {
		t.Fatal("the duplicate apply did not report the change hold")
	}
	if err := os.Remove(marker); err != nil {
		t.Fatalf("undo the change: %v", err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	s.release()
	pull := step("read released state", nil, "state", "pull")
	pull.Env = retry.Env
	pull.Redact = true
	var state struct {
		Lineage string `json:"lineage"`
	}
	if err := json.Unmarshal([]byte(env.Step(ctx, t, pull).Stdout), &state); err != nil ||
		state.Lineage == "" || state.Lineage == "merge-test" {
		t.Fatal("release did not replace the original lineage")
	}
	next := step("apply after release", checkTofuHTTPApplied(), args...)
	next.Env = retry.Env
	env.Step(ctx, t, next)
}
