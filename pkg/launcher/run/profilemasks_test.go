package run_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
	"opendustpan.org/opendustpan/pkg/launcher/session"
)

// keepingScript is a program named tofu that leaves the values file in a file of the
// test, as an output of a tool can.
const keepingScript = `#!/bin/sh
for a in "$@"; do
  case "$a" in
  -var-file=*) cat "${a#-var-file=}" >"$KEEP"; echo "kept" ;;
  esac
done
`

// profilePhase returns a phase with a tool step that leaves its values in a file, and
// a hook step that prints the file.
func profilePhase(t *testing.T) (*fakeServer, runConfig) {
	t.Helper()

	dir := t.TempDir()
	kept := filepath.Join(dir, "kept")

	// #nosec G306 -- the step runs the script.
	if err := os.WriteFile(filepath.Join(dir, "tofu"), []byte(keepingScript), 0o755); err != nil {
		t.Fatal(err)
	}

	tool := step("plan", "tofu", "plan")
	tool.Role, tool.TakesValues, tool.Env = string(job.RoleTool), true, map[string]string{"KEEP": kept}

	f := newFake(tool, step("show", "cat", kept))
	f.assignment.Profiles = jobProfiles()
	creds := profileCredentials()
	f.credentials = func(string) *session.Response { return answer(200, &creds) }

	rc := config(t, f)
	rc.Path = dir + string(os.PathListSeparator) + rc.Path

	return f, rc
}

// TestLaterStepHidesTheProfile proves that a hook step that prints a file of the tool
// shows no secret of the profile.
func TestLaterStepHidesTheProfile(t *testing.T) {
	t.Parallel()

	f, rc := profilePhase(t)
	wantExit(t, rc, launcher.ExitOK)

	log := f.log("show")
	if f.finish == nil || !f.finish.Succeeded || !strings.Contains(log, launcher.MaskText) {
		t.Fatalf("finish = %+v, log %q, want a masked value", f.finish, log)
	}

	if strings.Contains(log, profileSecret) {
		t.Error("the log of the hook step holds the secret of the profile")
	}
}

// TestLaterStepAfterARestart proves that a hook step does not start when the launcher
// lost the secrets of the tool step before it.
func TestLaterStepAfterARestart(t *testing.T) {
	t.Parallel()

	f, rc := profilePhase(t)

	st := run.StepState{
		Name: "plan", State: "done", ExitCode: 0, Reason: "", StartedAt: "2026-12-05T12:00:00Z",
		FinishedAt: "2026-12-05T12:00:01Z", NextLogSeq: 1, LogChunks: 1, LogSHA256: sum("kept\n"), LogNotStore: false,
		Pid: 0, PidStart: "", BootID: "", Sid: 0, Reported: false, CleanupMode: "", SweepFailure: "",
		UnstoredState: nil,
	}
	if err := rc.StepState.Store("plan", st); err != nil {
		t.Fatal(err)
	}

	wantExit(t, rc, launcher.ExitOK)

	if f.finish == nil || f.finish.Succeeded || !strings.Contains(f.finish.Message, "cannot hide the secrets") {
		t.Errorf("finish = %+v, want a refused step", f.finish)
	}
}
