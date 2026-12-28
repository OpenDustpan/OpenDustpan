//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
)

// cancelApplyLimit bounds one run of the real tool.
const cancelApplyLimit = 90 * time.Second

// TestCanceledApplyKeepsItsState cancels a job while its real `tofu apply` runs, and
// then interrupts the tool as a runner does. The tool saves the resource that it made
// and releases its lock with the job token. After the cancel, the token starts no new
// run of the tool.
//
// The workspace has a state before the cancel. OpenTofu reads the state again before
// the first save of a workspace with no state, and the server refuses this read after
// a cancel.
func TestCanceledApplyKeepsItsState(t *testing.T) {
	t.Parallel()

	cli := installOneVersion(t, e2e.OpenTofu())

	for _, store := range databasesUnderTest(t) {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			canceledApply(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store), cli)
		})
	}
}

func canceledApply(t *testing.T, env *e2e.Env, cli e2e.Install) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), cancelApplyLimit)
	defer cancel()

	run, issued := jobTokenOfAJob(t, env)
	env.PassApplyOfJob(ctx, t, run.job)

	started, release := make(chan struct{}), make(chan struct{})
	gate := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		close(started)

		select {
		case <-release:
		case <-ctx.Done():
		}
	}))
	defer gate.Close()

	dir := t.TempDir()
	base := fmt.Sprintf(`terraform {
  backend "http" {
    address        = %[1]q
    lock_address   = %[1]q
    unlock_address = %[1]q
  }
}
resource "terraform_data" "base" { input = "base" }
`, env.URL+"/tofu/state/"+e2e.Namespace+"/"+jobsUnit)
	credentials := []string{"TF_HTTP_USERNAME=job", "TF_HTTP_PASSWORD=" + issued.Token}

	writeFile(t, filepath.Join(dir, "main.tf"), base)

	for _, args := range [][]string{
		{"init", "-input=false", "-no-color"}, {"apply", "-auto-approve", "-input=false", "-no-color"},
	} {
		if res, err := env.RunAs(ctx, cli, dir, credentials, args...); err != nil || res.ExitCode != 0 {
			t.Fatalf("%s = %d, %v:\n%s%s", args[0], res.ExitCode, err, res.Stdout, res.Stderr)
		}
	}

	// The provisioner runs in a shell whose parent is OpenTofu. After the cancel it
	// sends the interrupt that the runner sends to its step.
	writeFile(t, filepath.Join(dir, "main.tf"), base+fmt.Sprintf(`
resource "terraform_data" "saved" { input = "saved" }
resource "terraform_data" "stopped" {
  depends_on = [terraform_data.saved]
  provisioner "local-exec" {
    command = "curl -qfsS --noproxy '*' %s; kill -INT $PPID; sleep 30"
  }
}
`, gate.URL))

	type outcome struct {
		res e2e.Result
		err error
	}

	done := make(chan outcome, 1)

	go func() {
		res, err := env.RunAs(ctx, cli, dir, credentials, "apply", "-auto-approve", "-input=false", "-no-color")
		done <- outcome{res, err}
	}()

	select {
	case <-started:
	case out := <-done:
		t.Fatalf("apply ended before its provisioner = %d, %v:\n%s%s",
			out.res.ExitCode, out.err, out.res.Stdout, out.res.Stderr)
	}

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobActionsAgent, Name: "cancel the apply", Method: http.MethodPost,
		Path: jobPath(e2e.Namespace, run.job) + "/cancel", Body: `{"reason":"wrong branch"}`, Want: http.StatusOK,
		Scheme: "token", Check: claimedJobState(run.job, "canceling"),
	})
	close(release)

	out := <-done
	if out.err != nil || out.res.ExitCode == 0 {
		t.Fatalf("interrupted apply = %d, %v, want a failure:\n%s%s",
			out.res.ExitCode, out.err, out.res.Stdout, out.res.Stderr)
	}

	checkCanceledState(ctx, t, env)

	res, err := env.RunAs(ctx, cli, dir, credentials, "plan", "-input=false", "-no-color")
	if err != nil || res.ExitCode == 0 {
		t.Fatalf("plan with the token of a canceled job = %d, %v, want a failure", res.ExitCode, err)
	}
}

// lockedDoc is the lock of a workspace document.
type lockedDoc struct {
	Data lockedData `json:"data"`
}

type lockedData struct {
	Attributes lockedAttributes `json:"attributes"`
}

type lockedAttributes struct {
	Locked bool `json:"locked"`
}

// checkCanceledState checks that the current state holds the resource that the apply
// made, and that no lock stays.
func checkCanceledState(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	status, body, err := env.TFEStatusA(ctx, http.MethodGet, "/tofu/state/"+e2e.Namespace+"/"+jobsUnit, "")
	if err != nil || status != http.StatusOK || !strings.Contains(body, `"saved"`) {
		t.Fatalf("state after the cancel = %d, %v: %s", status, err, body)
	}

	ws := env.WorkspaceIDByName(ctx, t, jobsUnit)

	status, body, err = env.TFEStatusA(ctx, http.MethodGet, "/api/v2/workspaces/"+ws, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("workspace after the cancel = %d, %v", status, err)
	}

	var doc lockedDoc
	if err = json.Unmarshal([]byte(body), &doc); err != nil || doc.Data.Attributes.Locked {
		t.Fatalf("the workspace is locked after the cancel, or its document is not valid: %v", err)
	}
}
