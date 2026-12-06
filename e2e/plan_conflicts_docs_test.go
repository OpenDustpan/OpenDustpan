//go:build e2e

package e2e_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// planConflictsDocsPage is the explanation page that this step runs.
const planConflictsDocsPage = "docs/explanation/plan-conflicts.md"

// planConflictsDocsCommand is the command of the page.
const planConflictsDocsCommand = "tofu show -json plan.tfplan"

// planConflictsTofuConfig is a project with the built-in terraform_data
// resource, so the plan needs no provider download.
const planConflictsTofuConfig = `resource "terraform_data" "web" {
  input = "hello"
}
`

// TestPlanConflictsDocs proves that the commands of the explanation page run
// as written and that each reason row names the command. It makes the plan
// file that the command reads with the pinned OpenTofu CLI.
func TestPlanConflictsDocs(t *testing.T) {
	t.Parallel()

	page := planConflictsDocsPageText(t)
	planConflictsDocsReasonsNameTheCommand(t, page)

	commands := planConflictsDocsCommands(page)
	if len(commands) == 0 {
		t.Fatalf("%s holds no command", planConflictsDocsPage)
	}

	for _, command := range commands {
		// The test runs only the command that it knows. A new command on the
		// page needs a new case here.
		if command != planConflictsDocsCommand {
			t.Fatalf("the page holds the command %q, want %q", command, planConflictsDocsCommand)
		}
	}

	tofu := planConflictsInstallTofu(t)

	dir := t.TempDir()

	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(planConflictsTofuConfig), 0o600); err != nil {
		t.Fatalf("write main.tf: %v", err)
	}

	env := append(
		os.Environ(),
		"PATH="+tofu.Dir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"HOME="+dir,
		"TF_IN_AUTOMATION=1",
	)

	planConflictsInit(t, tofu.Binary(), dir, env)
	planConflictsMakePlan(t, tofu.Binary(), dir, env)

	for _, command := range commands {
		body := string(planConflictsShow(t, tofu.Binary(), dir, env))
		if !strings.Contains(body, `"resource_changes"`) ||
			!strings.Contains(body, "terraform_data.web") {
			t.Fatalf("the command %q printed no resource change: %s", command, body)
		}
	}
}

// planConflictsInstallTofu installs the pinned OpenTofu CLI.
func planConflictsInstallTofu(t *testing.T) e2e.Install {
	t.Helper()

	version := e2e.OpenTofu().Single()
	if version == "" {
		t.Fatal("the OpenTofu matrix holds no version")
	}

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	tofu, err := sharedFetcher(t).Install(installCtx, e2e.OpenTofu(), version)
	if err != nil {
		t.Fatalf("install %s %s: %v", e2e.OpenTofu().Name, version, err)
	}

	return tofu
}

// planConflictsInit runs the page's init command.
func planConflictsInit(t *testing.T, bin, dir string, env []string) {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), bin, "init", "-input=false", "-no-color")
	cmd.Dir, cmd.Env = dir, env

	planConflictsRun(t, cmd)
}

// planConflictsMakePlan writes the plan file that the page's command reads.
func planConflictsMakePlan(t *testing.T, bin, dir string, env []string) {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), bin, "plan", "-input=false", "-no-color", "-out=plan.tfplan")
	cmd.Dir, cmd.Env = dir, env

	planConflictsRun(t, cmd)
}

// planConflictsShow runs the page's command and returns its output.
func planConflictsShow(t *testing.T, bin, dir string, env []string) []byte {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), bin, "show", "-json", "plan.tfplan")
	cmd.Dir, cmd.Env = dir, env

	return planConflictsRun(t, cmd)
}

// planConflictsRun runs one command and returns its output.
func planConflictsRun(t *testing.T, cmd *exec.Cmd) []byte {
	t.Helper()

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run %q: %v: %s", cmd.Args, err, out)
	}

	return out
}

// planConflictsDocsReasonsNameTheCommand proves that each reason row of the
// page names the command that shows the plan.
func planConflictsDocsReasonsNameTheCommand(t *testing.T, page string) {
	t.Helper()

	for _, reason := range []string{
		"`closure-reaches-other-plan`",
		"`closure-not-in-write-set`",
		"`closure-unproven`",
	} {
		if !planConflictsDocsReasonRowNamesCommand(page, reason) {
			t.Errorf("%s has no %s row that names %q", planConflictsDocsPage, reason, planConflictsDocsCommand)
		}
	}
}

// planConflictsDocsReasonRowNamesCommand reports whether one row that names
// reason also names the command.
func planConflictsDocsReasonRowNamesCommand(page, reason string) bool {
	for line := range strings.SplitSeq(page, "\n") {
		if strings.Contains(line, reason) {
			return strings.Contains(line, planConflictsDocsCommand)
		}
	}

	return false
}

// planConflictsDocsCommands returns the command lines of the page.
func planConflictsDocsCommands(page string) []string {
	var commands []string

	for line := range strings.SplitSeq(page, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "tofu ") {
			commands = append(commands, line)
		}
	}

	return commands
}

// planConflictsDocsPageText returns the text of the page.
func planConflictsDocsPageText(t *testing.T) string {
	t.Helper()

	root, err := os.OpenRoot("..")
	if err != nil {
		t.Fatalf("open the repository: %v", err)
	}

	data, readErr := root.ReadFile(planConflictsDocsPage)
	closeErr := root.Close()

	if readErr != nil || closeErr != nil {
		t.Fatalf("read %s: %v %v", planConflictsDocsPage, readErr, closeErr)
	}

	return string(data)
}
