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

// TestRunStepsAsAStepUser runs a real step as the step user 3000:3000 through
// the step child and checks the user of the process, the owner of the work
// directories, the runAs of the step end, and that the step root is gone.
func TestRunStepsAsAStepUser(t *testing.T) {
	t.Parallel()

	if os.Geteuid() != 0 {
		t.Skip("the test starts a process as another user: it needs user 0")
	}

	f := newFake(step("who", "id", "-u"), step("grp", "id", "-g"))
	rc := config(t, f)

	paths := stepUserDirs(t, rc.workDir)
	secrets, child := paths.secrets, paths.child

	rc.StepUser = &launcher.StepUser{UID: 3000, GID: 3001}
	rc.SecretsDir = secrets
	rc.Capabilities = func() (runner.CapabilitySets, error) { return runner.StepUserCapabilities(), nil }

	run.SetChildExe(rc.Config, child)

	wantExit(t, rc, launcher.ExitOK)

	if got := f.log("who"); !strings.HasSuffix(got, "3000\n") {
		t.Fatalf("log of who = %q, want the user 3000", got)
	}

	if got := f.log("grp"); !strings.HasSuffix(got, "3001\n") {
		t.Fatalf("log of grp = %q, want the group 3001", got)
	}

	if end := f.ends["who"]; string(end.RunAs) != `{"uid":3000,"gid":3001}` {
		t.Fatalf("end of who = %+v, want runAs 3000:3001", end)
	}

	entries, err := os.ReadDir(secrets)
	if err != nil || len(entries) != 1 || entries[0].Name() != "child" {
		t.Fatalf("memory volume = %v, %v, want the step root removed", entries, err)
	}
}

// stepUserDirs makes the directories that a step user needs, and returns the
// memory volume directory and the step child program in it.
func stepUserDirs(t *testing.T, workDir string) stepUserPaths {
	t.Helper()

	secrets := t.TempDir()

	for _, d := range []string{filepath.Dir(workDir), filepath.Dir(secrets), secrets} {
		if err := syscall.Chmod(d, 0o711); err != nil {
			t.Fatalf("chmod %s: %v", d, err)
		}
	}

	if err := syscall.Chmod(workDir, 0o777); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatalf("executable: %v", err)
	}

	child := filepath.Join(secrets, "child")
	if err = os.Link(self, child); err != nil {
		t.Skipf("the test binary cannot be linked: %v", err)
	}

	return stepUserPaths{secrets: secrets, child: child}
}

// stepUserPaths are the memory volume directory and the step child program.
type stepUserPaths struct {
	secrets, child string
}
