//go:build linux

package run_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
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

// TestARunRefusesWhenTheCapabilitiesChangeAfterTheStartCheck is the proof of
// the check before the first child. The launcher gives the right sets to the
// start check and a set with one more capability to each later read. The run
// must exit with the sandbox code and start no step. If the check before the
// first child is removed, the run starts the step and the test fails.
func TestARunRefusesWhenTheCapabilitiesChangeAfterTheStartCheck(t *testing.T) {
	t.Parallel()

	if os.Geteuid() != 0 {
		t.Skip("the test starts a process as another user: it needs user 0")
	}

	f := newFake(step("who", "id", "-u"))
	rc := config(t, f)

	paths := stepUserDirs(t, rc.workDir)

	rc.StepUser = &launcher.StepUser{UID: 3000, GID: 3001}
	rc.SecretsDir = paths.secrets

	var reads atomic.Int32

	rc.Capabilities = func() (runner.CapabilitySets, error) {
		sets := runner.StepUserCapabilities()
		if reads.Add(1) > 1 {
			// Capability 21 is CAP_SYS_ADMIN.
			sets.Permitted |= 1 << 21
		}

		return sets, nil
	}

	run.SetChildExe(rc.Config, paths.child)

	wantExit(t, rc, launcher.ExitSandbox)

	if got := f.log("who"); got != "" {
		t.Fatalf("log of who = %q, want no step to start", got)
	}

	if n := reads.Load(); n != 2 {
		t.Fatalf("capability reads = %d, want 2: the start check and the check before the first child", n)
	}
}

// TestARunRefusesWhenTheSecondCapabilityReadFails is the proof of the error
// check of the read before the first child. The launcher gives the right sets
// to each read, and an error to the second read. The sets are valid, so only
// the error refuses the run. The run must exit with the sandbox code and start
// no step. If the error check is removed, the run starts the step and the test
// fails.
func TestARunRefusesWhenTheSecondCapabilityReadFails(t *testing.T) {
	t.Parallel()

	if os.Geteuid() != 0 {
		t.Skip("the test starts a process as another user: it needs user 0")
	}

	f := newFake(step("who", "id", "-u"))
	rc := config(t, f)

	paths := stepUserDirs(t, rc.workDir)

	rc.StepUser = &launcher.StepUser{UID: 3000, GID: 3001}
	rc.SecretsDir = paths.secrets

	var reads atomic.Int32

	rc.Capabilities = func() (runner.CapabilitySets, error) {
		sets := runner.StepUserCapabilities()
		if reads.Add(1) > 1 {
			return sets, errCapabilityRead
		}

		return sets, nil
	}

	run.SetChildExe(rc.Config, paths.child)

	wantExit(t, rc, launcher.ExitSandbox)

	if got := f.log("who"); got != "" {
		t.Fatalf("log of who = %q, want no step to start", got)
	}

	if n := reads.Load(); n != 2 {
		t.Fatalf("capability reads = %d, want 2: the start check and the check before the first child", n)
	}
}

// errCapabilityRead is the error of a failed read of the capability sets.
var errCapabilityRead = errors.New("the capability read failed in the test")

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
