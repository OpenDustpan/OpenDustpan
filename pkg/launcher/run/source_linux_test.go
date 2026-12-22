//go:build linux

package run_test

import (
	"os"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
)

// withStepUser makes the steps of rc run as the user 3000 through the real step child.
// It skips the test when the test process cannot start a process as another user.
func withStepUser(t *testing.T, rc runConfig) {
	t.Helper()

	if os.Geteuid() != 0 {
		t.Skip("the test starts a process as another user: it needs user 0")
	}

	paths := stepUserDirs(t, rc.workDir)

	rc.StepUser = &launcher.StepUser{UID: 3000, GID: 3001}
	rc.SecretsDir = paths.secrets
	rc.Capabilities = stepUserSets

	run.SetChildExe(rc.Config, paths.child)
}
