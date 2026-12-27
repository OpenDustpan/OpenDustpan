//go:build linux

package run_test

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
	"opendustpan.org/opendustpan/pkg/runner"
)

// asStepUser makes cfg run its steps as the user 3000:3001 through a real step
// child.
func asStepUser(t *testing.T, cfg runConfig) {
	t.Helper()

	if os.Geteuid() != 0 {
		t.Skip("the test starts a process as another user: it needs user 0")
	}

	paths := stepUserDirs(t, cfg.workDir)
	cfg.StepUser = &launcher.StepUser{UID: 3000, GID: 3001}
	cfg.SecretsDir = paths.secrets
	cfg.Capabilities = func() (runner.CapabilitySets, error) { return runner.StepUserCapabilities(), nil }

	run.SetChildExe(cfg.Config, paths.child)
}

// TestStepUserPlanPhaseStoresItsPlan checks that the launcher uploads a plan
// file that only the step user can read.
func TestStepUserPlanPhaseStoresItsPlan(t *testing.T) {
	t.Parallel()

	f := newFake(planStep("plan", "umask 077; printf %s '"+planText+"' > tfplan", output(planKind, planPath)))
	cfg := config(t, f)
	asStepUser(t, cfg)
	wantExit(t, cfg, launcher.ExitOK)

	if f.finish == nil || !f.finish.Succeeded || f.planParts[planKind] != planText || len(f.commits) != 1 {
		t.Fatalf("finish = %+v, parts = %q, want the stored plan", f.finish, f.planParts)
	}
}

// TestStepUserPlanPhaseWithoutAFile checks that the answer of the step child for
// a missing file gives the reason that names the output.
func TestStepUserPlanPhaseWithoutAFile(t *testing.T) {
	t.Parallel()

	f := newFake(planStep("plan", "true", output(planKind, planPath)))
	cfg := config(t, f)
	asStepUser(t, cfg)
	wantExit(t, cfg, launcher.ExitOK)
	wantFailed(t, f, `the phase left no output "plan-apply" at "tfplan"`)
}

// TestStepUserApplyPhaseGetsTheStoredPlan checks that the step user owns the
// plan file, with mode 0600, and that it holds the plan of the plan phase.
func TestStepUserApplyPhaseGetsTheStoredPlan(t *testing.T) {
	t.Parallel()

	f := applyFake(t, step("apply-init", "true"), step("apply", "sh", "-c", "stat -c '%a %u %g' tfplan; cat tfplan"))
	cfg := config(t, f)
	asStepUser(t, cfg)
	wantExit(t, cfg, launcher.ExitOK)

	if got := f.log("apply"); got != "600 3000 3001\n"+planText {
		t.Fatalf("log of apply = %q, want the plan of the step user", got)
	}
}

// TestStepUserApplyPhaseRefusesAChangedPlan checks that a step of the step user
// that changes the plan stops the next step.
func TestStepUserApplyPhaseRefusesAChangedPlan(t *testing.T) {
	t.Parallel()

	f := applyFake(t, step("apply-init", "sh", "-c", "echo other > tfplan"), step("apply", "cat", planPath))
	cfg := config(t, f)
	asStepUser(t, cfg)
	wantExit(t, cfg, launcher.ExitOK)
	wantFailed(t, f, "is not the plan of the plan phase")

	if len(cfg.audit.calls) != 1 {
		t.Fatalf("audit = %+v, want one refusal", cfg.audit.calls)
	}
}

// TestStepUserVariableFile checks that the step user owns the file of the run
// variables, with mode 0600.
func TestStepUserVariableFile(t *testing.T) {
	t.Parallel()

	f := newFake(tofuPlanStep())
	giveVariables(f, map[string]string{"password": `"` + secretVariable + `"`, "n": "5"})

	cfg := variableRun(t, f, variableScript)
	asStepUser(t, cfg)
	openToStepUser(t, cfg)
	wantExit(t, cfg, launcher.ExitOK)

	if f.finish == nil || !f.finish.Succeeded || !strings.Contains(f.log("plan"), "file-found") {
		t.Fatalf("finish = %+v, log = %q", f.finish, f.log("plan"))
	}
}

// openToStepUser lets the step user run the program tofu of cfg.
func openToStepUser(t *testing.T, cfg runConfig) {
	t.Helper()

	dir, _, _ := strings.Cut(cfg.Path, string(os.PathListSeparator))
	for _, path := range []string{filepath.Dir(dir), dir, filepath.Join(dir, "tofu")} {
		if err := syscall.Chmod(path, 0o755); err != nil {
			t.Fatalf("open %s to the step user: %v", path, err)
		}
	}
}
