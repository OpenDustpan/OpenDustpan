package run_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

const (
	displayKind = "plan-display"
	// planValue is a value that the readable plan holds in plain text.
	planValue = "a value of the plan"
)

// programOutput returns the readable plan that a shell script writes.
func programOutput(script string) protocol.Output {
	return protocol.Output{
		Kind:           displayKind,
		Path:           "",
		Args:           []string{"sh", "-c", script},
		StandardOutput: false,
		Needed:         false,
	}
}

// TestAProgramWritesTheReadablePlan checks that the launcher stores the standard
// output of the program of an output, and that no part of that output and no
// error text of the program reaches a log. The program has the directory of its
// step.
func TestAProgramWritesTheReadablePlan(t *testing.T) {
	t.Parallel()

	f := newFake(
		planStep("plan", "printf %s '"+planText+"' > tfplan; printf %s '"+planValue+"' > show.json",
			output(planKind, planPath), programOutput("cat show.json; cat show.json >&2")),
		step("after", "true"),
	)
	cfg := config(t, f)
	wantExit(t, cfg, launcher.ExitOK)

	if f.finish == nil || !f.finish.Succeeded || len(f.commits) != 1 || len(f.commits[0].Parts) != 2 {
		t.Fatalf("finish = %+v, commits = %+v, want one plan with two parts", f.finish, f.commits)
	}

	if f.planParts[displayKind] != planValue || f.planParts[planKind] != planText {
		t.Fatalf("parts = %q, want the output of the program and the plan file", f.planParts)
	}

	log := f.log("plan")
	if strings.Contains(log, planValue) || !strings.Contains(log, `"cat show.json; cat show.json >&2"`) {
		t.Fatalf("log = %q, want the program and not its output", log)
	}

	left, err := filepath.Glob(filepath.Join(cfg.WorkDir, "output-*"))
	if err != nil || len(left) != 0 {
		t.Fatalf("files = %v, %v, want no file of the output", left, err)
	}

	wantNoOpenFile(t, cfg.WorkDir)
}

// wantNoOpenFile checks that this process has no open file of an output in dir.
func wantNoOpenFile(t *testing.T, dir string) {
	t.Helper()

	const fds = "/proc/self/fd"

	entries, err := os.ReadDir(fds)
	if err != nil {
		t.Logf("cannot list the open files: %v", err)

		return
	}

	for _, e := range entries {
		// A descriptor of another test can close at any time.
		if name, err := os.Readlink(filepath.Join(fds, e.Name())); err == nil &&
			strings.HasPrefix(name, filepath.Join(dir, "output-")) {
			t.Errorf("the file %q is open after the run", name)
		}
	}
}

// TestAProgramAboveItsTimeoutStoresNoPlan checks a program that ends with
// success after the launcher stopped it at its timeout.
func TestAProgramAboveItsTimeoutStoresNoPlan(t *testing.T) {
	t.Parallel()

	step := planStep("plan", "true", programOutput("trap 'echo late; exit 0' INT; while :; do sleep 0.05; done"))
	step.Timeout = protocol.FromStd(time.Second)

	f := newFake(step)
	wantExit(t, config(t, f), launcher.ExitOK)
	wantFailed(t, f, `the program of output "plan-display" failed: `)
	wantNoPlan(t, f, "failed: ")
}

// TestAProgramGetsNoCredentials checks that the program of an output gets no
// helper socket, although its tool step has one.
func TestAProgramGetsNoCredentials(t *testing.T) {
	t.Parallel()

	script := `printf '<%s>' "$` + launcher.EnvHelperSocket + `"`
	tool := toolStep(script)
	tool.Outputs = []protocol.Output{programOutput(script)}

	f := newFake(tool)
	wantExit(t, config(t, f), launcher.ExitOK)

	if got := f.log("tool"); strings.Contains(got, "<>") || !strings.Contains(got, "</") {
		t.Fatalf("log = %q, want the helper socket for the step", got)
	}

	if got := f.planParts[displayKind]; got != "<>" {
		t.Fatalf("part = %q, want no helper socket for the program", got)
	}
}

// TestAFailedProgramStoresNoPlan is the table of a program that gives no complete
// output: the server stores no plan, the phase fails, and no later step starts.
func TestAFailedProgramStoresNoPlan(t *testing.T) {
	t.Parallel()

	cases := []struct{ name, script, want string }{
		{
			"an exit code",
			"echo " + planValue + "; exit 3",
			`the program of output "plan-display" ended with exit code 3`,
		},
		{"no output", "true", `the program of output "plan-display" wrote nothing`},
		{"a signal", "echo x; kill -9 $$", `the program of output "plan-display" ended with exit code 137`},
		{
			"an output above the limit",
			"head -c 268435457 /dev/zero",
			`output "plan-display" has more than 268435456 bytes`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFake(
				planStep("plan", "echo x > tfplan", output(planKind, planPath), programOutput(tc.script)),
				step("after", "true"),
			)
			wantExit(t, config(t, f), launcher.ExitOK)
			wantFailed(t, f, tc.want)
			wantNoPlan(t, f, tc.want)

			if f.streams != 0 || strings.Contains(strings.ReplaceAll(f.log("plan"), tc.script, ""), planValue) {
				t.Fatalf("streams = %d, log = %q, want no upload and no output", f.streams, f.log("plan"))
			}
		})
	}
}

// TestAProgramThatDoesNotExist checks the reason of a program that is not in the
// image.
func TestAProgramThatDoesNotExist(t *testing.T) {
	t.Parallel()

	o := programOutput("")
	o.Args = []string{"no-such-program"}

	f := newFake(planStep("plan", "true", o))
	wantExit(t, config(t, f), launcher.ExitOK)
	wantFailed(t, f, `the program of output "plan-display" did not start`)
	wantNoPlan(t, f, "did not start")
}

// TestACancelEndsTheProgram checks that a cancel ends a program that runs, and
// that the server stores no plan.
func TestACancelEndsTheProgram(t *testing.T) {
	t.Parallel()

	started := filepath.Join(t.TempDir(), "started")
	f := newFake(planStep("plan", "true", programOutput("touch "+started+"; exec sleep 60")))
	f.renew = func(int) *session.Response {
		if _, err := os.Stat(started); err != nil {
			return nil
		}

		return answer(
			200,
			&protocol.RenewResponse{
				ExpiresAt:   time.Time{},
				Lease:       protocol.FromStd(time.Minute),
				Canceled:    true,
				SessionOpen: false,
			},
		)
	}

	cfg := config(t, f)
	cfg.RenewEvery = 20 * time.Millisecond
	wantExit(t, cfg, launcher.ExitOK)
	wantNoPlan(t, f, "the job was canceled")

	if want := "step plan: the job was canceled"; f.finish == nil || f.finish.Message != want {
		t.Fatalf("finish = %+v, want the reason %q alone", f.finish, want)
	}
}

// TestAProgramHasTheTimeThatItsStepLeft checks that the step and the program
// together have the timeout of the step: the time limit of the launcher counts
// that timeout once.
//
// The program never ends by itself in the test, and the reason names the limit
// that it had. So the result does not depend on the speed of the machine: a slow
// step only leaves less time for the program.
func TestAProgramHasTheTimeThatItsStepLeft(t *testing.T) {
	t.Parallel()

	const timeout, used = 10 * time.Second, time.Second

	step := planStep("plan", "sleep 1", programOutput("echo x; exec sleep 600"))
	step.Timeout = protocol.FromStd(timeout)

	const reason = `the program of output "plan-display" failed: the step did not end in `

	f := newFake(step)
	wantExit(t, config(t, f), launcher.ExitOK)
	wantFailed(t, f, reason)
	wantNoPlan(t, f, "failed: ")

	_, text, _ := strings.Cut(f.finish.Message, reason)

	limit, err := time.ParseDuration(strings.TrimSuffix(text, "."))
	if err != nil {
		t.Fatalf("message = %q, want the limit at the end: %v", f.finish.Message, err)
	}

	if limit <= 0 || limit > timeout-used {
		t.Fatalf("limit of the program = %v, want more than 0 and at most %v", limit, timeout-used)
	}
}
