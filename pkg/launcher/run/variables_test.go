package run_test

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// secretVariable is the text that no log and no message may hold.
const secretVariable = "LEAK-s3cr3t"

// tofuPlanStep returns a tool step that runs tofu plan.
func tofuPlanStep() protocol.Step {
	s := toolStep("")
	s.Name, s.Args = "plan", []string{"tofu", "-chdir=.", "plan", "-input=false"}

	return s
}

// giveVariables makes f answer with the variables, in the order of their names.
func giveVariables(f *fakeServer, vars map[string]string) {
	f.assignment.Variables = true
	f.variables = func() *session.Response {
		list := protocol.RunVariables{Variables: nil}
		for _, name := range slices.Sorted(maps.Keys(vars)) {
			list.Variables = append(list.Variables, protocol.RunVariable{Name: name, Value: vars[name]})
		}

		return answer(200, &list)
	}
}

// variableRun returns the config of a plan phase whose program tofu runs script.
func variableRun(t *testing.T, f *fakeServer, script string) runConfig {
	t.Helper()

	cfg := tofuConfig(t, f, script)
	run.ReadFileSetVersion(cfg.Config)
	f.version = runner.FileSetAssignmentVersion
	f.assignment.Phase = "plan"

	return cfg
}

// variableScript checks the file that the plan step gets, and leaves its path for
// the next step.
const variableScript = `[ "$1 $2 $4 $#" = "-chdir=. plan -input=false 4" ] || exit 8
f="${3#-var-file=}"
[ "$(stat -c '%a %u' "$f")" = "600 $(id -u)" ] || exit 9
[ "$(dirname "$f")" = "$(dirname "$TF_CLI_CONFIG_FILE")" ] || exit 7
[ "$(cat "$f")" = 'n = 5
password = "` + secretVariable + `"' ] || exit 6
echo "$f" > "$HOME/path"; echo file-found`

// TestVariableFile proves the file of the run variables: only the user of the
// step reads it, it is in the directory of the step on the memory volume, the
// argument follows the word plan, and the file is gone for the next step. No
// other step gets the argument.
//
// Removal test: skip the removal of the directory of the step.
func TestVariableFile(t *testing.T) {
	t.Parallel()

	f := newFake(toolStep(`echo "init:$#"`), tofuPlanStep(), step("after", "sh", "-c",
		`test -s "$HOME/path" && test ! -e "$(cat "$HOME/path")" && echo gone`))
	giveVariables(f, map[string]string{"password": `"` + secretVariable + `"`, "n": "5"})

	cfg := variableRun(t, f, variableScript)
	wantExit(t, cfg, launcher.ExitOK)

	if f.finish == nil || !f.finish.Succeeded {
		t.Fatalf("finish = %+v, plan log %q", f.finish, f.log("plan"))
	}

	for name, want := range map[string]string{"tool": "init:0", "plan": "file-found", "after": "gone"} {
		if got := f.log(name); !strings.Contains(got, want) {
			t.Errorf("log of the step %q = %q, want %q", name, got, want)
		}
	}
}

// TestVariablesMasked proves that no step shows a run variable: not the plan step,
// and not a later step that prints the plan.
//
// Removal test: add the expression only, or mask the plan step only.
func TestVariablesMasked(t *testing.T) {
	t.Parallel()

	cases := map[string]struct{ value, print string }{
		"string":          {`"` + secretVariable + `"`, "printf '%s' '" + secretVariable + "'"},
		"expression":      {`"` + secretVariable + `"`, `printf '"%s"' '` + secretVariable + "'"},
		"split in two":    {`"` + secretVariable + `"`, "printf LEAK-; sleep 0.2; printf s3cr3t"},
		"in a list":       {`["a", "` + secretVariable + `"]`, "printf '%s' '" + secretVariable + "'"},
		"in an object":    {"{\n k = \"" + secretVariable + "\"\n}", "printf '%s' '" + secretVariable + "'"},
		"escapes":         {`"LEAK\ns3cr3t"`, `printf 'LEAK\ns3cr3t'`},
		"escapes as text": {`"LEAK\ns3cr3t"`, `printf '%s' 'LEAK\ns3cr3t'`},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFake(tofuPlanStep(), step("show", "sh", "-c", tc.print+"; echo :end"))
			giveVariables(f, map[string]string{"v": tc.value})

			cfg := variableRun(t, f, tc.print+"; echo :end")
			wantExit(t, cfg, launcher.ExitOK)

			for _, name := range []string{"plan", "show"} {
				got := f.log(name)
				if !strings.Contains(got, launcher.MaskText) || !strings.Contains(got, ":end") ||
					strings.Contains(got, "LEAK") || strings.Contains(got, "s3cr3t") {
					t.Errorf("log of the step %q = %q, want the value masked", name, got)
				}
			}
		})
	}
}

// TestNoStepWithoutItsVariables proves that no step starts when the launcher
// has no variables that it can use, and that no message holds a value.
//
// Removal test: ignore the error of the request or of the check.
func TestNoStepWithoutItsVariables(t *testing.T) {
	t.Parallel()

	raw := func(body string) *session.Response {
		return &session.Response{Status: 200, Body: []byte(body), RetryAfter: 0}
	}
	cases := map[string]struct {
		answer *session.Response
		want   string
	}{
		"refused":         {refusal(500, protocol.ErrorInvalid), "ask for the run variables"},
		"none":            {raw(`{"variables":[]}`), "the server gave none"},
		"not JSON":        {raw(`{"variables":"LEAK`), "is not valid"},
		"second variable": {raw(`{"variables":[{"name":"a","value":"\"LEAK\"\nb = 1"}]}`), "text follows the value"},
		"bad name":        {raw(`{"variables":[{"name":"LEAK = 1\nb","value":"1"}]}`), "the name of variable 1"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFake(tofuPlanStep())
			giveVariables(f, nil)
			f.variables = func() *session.Response { return tc.answer }

			cfg := variableRun(t, f, "echo ran")
			wantExit(t, cfg, launcher.ExitOK)

			if len(f.begun) != 0 || f.finish == nil || f.finish.Succeeded ||
				!strings.Contains(f.finish.Message, tc.want) {
				t.Fatalf("begun = %v, finish = %+v, want no step and %q", f.begun, f.finish, tc.want)
			}

			if strings.Contains(f.finish.Message+cfg.messages.String(), "LEAK") {
				t.Errorf("a message holds the value: %q, %q", f.finish.Message, cfg.messages.String())
			}
		})
	}
}

// TestVariablesAreTriedAgain proves that a server that is busy does not fail the
// phase.
//
// Removal test: call the server one time only.
func TestVariablesAreTriedAgain(t *testing.T) {
	t.Parallel()

	f := newFake(tofuPlanStep())
	giveVariables(f, map[string]string{"n": "5"})

	calls, good := 0, f.variables
	f.variables = func() *session.Response {
		calls++
		if calls < 3 {
			return refusal(503, protocol.ErrorUnavailable)
		}

		return good()
	}

	wantExit(t, variableRun(t, f, "echo ran"), launcher.ExitOK)

	if calls != 3 || f.finish == nil || !f.finish.Succeeded {
		t.Errorf("%d calls, finish = %+v, want 3 calls and a phase that succeeded", calls, f.finish)
	}
}

// TestAStopEndsTheWaitForTheVariables proves that a stop ends the wait between two
// tries, and that the reason names the stop.
//
// Removal test: wait with the context of the phase.
func TestAStopEndsTheWaitForTheVariables(t *testing.T) {
	t.Parallel()

	f := newFake(tofuPlanStep())
	giveVariables(f, nil)

	stop, calls := make(chan struct{}), 0
	f.variables = func() *session.Response {
		calls++
		if calls == 1 {
			close(stop)
		}

		return refusal(503, protocol.ErrorUnavailable)
	}

	ended := false
	cfg := variableRun(t, f, "echo ran")
	cfg.Stop = stop
	cfg.Sleep = func(ctx context.Context, _ time.Duration) bool {
		select {
		case <-ctx.Done():
			ended = true
		case <-time.NewTimer(10 * time.Second).C:
		}

		return false
	}

	wantExit(t, cfg, launcher.ExitOK)

	if !ended || calls != 1 || len(f.begun) != 0 || f.finish == nil || f.finish.Succeeded ||
		strings.Contains(f.finish.Message, "run variables") {
		t.Errorf("ended = %v, %d calls, begun = %v, finish = %+v, want one call and the reason of the stop",
			ended, calls, f.begun, f.finish)
	}
}

// TestALostClaimEndsTheVariables proves that a launcher whose claim is lost at the
// request for the variables reports nothing more.
func TestALostClaimEndsTheVariables(t *testing.T) {
	t.Parallel()

	f := newFake(tofuPlanStep())
	giveVariables(f, nil)
	f.variables = func() *session.Response { return refusal(409, protocol.ErrorClaimLost) }

	wantExit(t, variableRun(t, f, "echo ran"), launcher.ExitClaimLost)

	if len(f.begun) != 0 || f.finish != nil {
		t.Errorf("begun = %v, finish = %+v, want no step and no report", f.begun, f.finish)
	}
}

// TestStepForcesLocalBackend proves that each step of an OpenTofu job runs
// OpenTofu in its own process, that a step cannot change this, and that a job of
// another tool does not get the variable.
//
// Removal test: remove the variable from the environment of a step.
func TestStepForcesLocalBackend(t *testing.T) {
	t.Parallel()

	const show = `echo "local:${TF_FORCE_LOCAL_BACKEND:-unset}"`

	for tool, want := range map[string]string{"opentofu": "local:1", "pulumi": "local:unset"} {
		f := newFake(toolStep(show), step("hook", "sh", "-c", show))
		f.assignment.Tool = tool
		wantExit(t, config(t, f), launcher.ExitOK)

		for _, name := range []string{"tool", "hook"} {
			if got := f.log(name); !strings.Contains(got, want) {
				t.Errorf("%s: log of the step %q = %q, want %q", tool, name, got, want)
			}
		}
	}

	hostile := step("hook", "sh", "-c", "echo ran")
	hostile.Env = map[string]string{launcher.EnvOpenTofuLocal: ""}
	f := newFake(hostile)
	wantExit(t, config(t, f), launcher.ExitOK)

	if strings.Contains(f.log("hook"), "ran") || f.finish == nil || f.finish.Succeeded {
		t.Errorf("log = %q, finish = %+v, want a refused step", f.log("hook"), f.finish)
	}
}

// TestPlanWord proves which argument lists take the run variables.
func TestPlanWord(t *testing.T) {
	t.Parallel()

	for args, want := range map[string]int{
		"tofu plan":                   1,
		"/usr/bin/tofu -chdir=a plan": 2,
		"tofu apply plan":             0,
		"tofu show plan":              0,
		"tofu -version":               0,
		"tofu":                        0,
		"terragrunt plan":             0,
		"sh plan":                     0,
	} {
		if got := run.PlanWord(strings.Fields(args)); got != want {
			t.Errorf("the word plan of %q = %d, want %d", args, got, want)
		}
	}

	if run.PlanWord(nil) != 0 {
		t.Error("an empty list has the word plan")
	}
}

// countVariables counts the requests for the run variables of f. A request before the code
// of the job is in the checkout fails the test.
func countVariables(t *testing.T, f *fakeServer, cfg runConfig) *int {
	t.Helper()

	asked, give := 0, f.variables
	f.variables = func() *session.Response {
		asked++

		if _, err := os.Stat(filepath.Join(cfg.workDir, "checkout", "infra", "main.tf")); err != nil {
			t.Errorf("the launcher asks for the variables before the code is there: %v", err)
		}

		return give()
	}

	return &asked
}

// TestVariablesComeAfterTheCode proves that the launcher asks for the run variables
// only when the code of the job is in the checkout. The plan step then runs in the
// directory of the code, with the file of the variables.
//
// Removal test: ask for the variables before the source.
func TestVariablesComeAfterTheCode(t *testing.T) {
	t.Parallel()

	f := newFake(tofuPlanStep())
	giveVariables(f, map[string]string{"n": "5"})

	cfg := variableRun(t, f, `cat main.tf "${3#-var-file=}"`)
	asked := countVariables(t, f, cfg)
	wantExit(t, cfg, launcher.ExitOK)

	got := f.log("plan")
	if *asked != 1 || !strings.Contains(got, "the code of the job") || !strings.Contains(got, "n = ") {
		t.Errorf("requests for the variables = %d, log %q, want one request, the code and the file", *asked, got)
	}
}

// TestNoVariablesAfterAFailedSource proves that the launcher never asks for the run
// variables of a job whose code failed: it holds no secret that no step can use.
//
// Removal test: ask for the variables before the source.
func TestNoVariablesAfterAFailedSource(t *testing.T) {
	t.Parallel()

	f := newFake(tofuPlanStep())
	giveVariables(f, map[string]string{"n": "5"})

	cfg := variableRun(t, f, "echo ran")
	asked := countVariables(t, f, cfg)
	f.assignment.Source.Commit = strings.Repeat("0", len(f.assignment.Source.Commit))

	wantExit(t, cfg, launcher.ExitSource)

	if *asked != 0 || len(f.begun) != 0 {
		t.Errorf("requests for the variables = %d, steps = %q, want none", *asked, f.begun)
	}
}

// TestRefusedGitRequestHidesAVariable proves that a git request that the launcher
// refuses puts no run variable in the end of the step, which goes to the audit log, or in
// the log of the launcher.
//
// Removal test: give the helper of the step no texts of the variables.
func TestRefusedGitRequestHidesAVariable(t *testing.T) {
	t.Parallel()

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("find the test program: %v", err)
	}

	// The helper of the test asks for the repository of the job, for acme/other
	// and with no path.
	f := newFake(tofuPlanStep())
	giveVariables(f, map[string]string{"v": `"acme/other"`})

	cfg := variableRun(t, f, helperVar+"=helper-git exec "+exe)
	f.assignment.GitCredentials = "forge"
	f.credentials = func(string) *session.Response {
		return answer(200, &protocol.CredentialsResponse{
			Token: stubBearer(), ExpiresAt: credentialExpiry(), Files: nil,
			Git: &protocol.GitCredential{
				Host: "git.example.test", Repository: "acme/infra", Username: "x-access-token",
				Token: stubBearer() + "-git", ExpiresAt: time.Date(2100, time.January, 1, 0, 0, 0, 0, time.UTC),
			}, Variables: nil, Values: nil, Secrets: nil, Profiles: nil, Withheld: nil,
		})
	}

	wantExit(t, cfg, launcher.ExitOK)

	want := []protocol.GitRefusal{
		{Reason: protocol.GitRefusedPath, Repository: "", Count: 1},
		{Reason: protocol.GitRefusedNoPath, Repository: "", Count: 1},
	}
	if got := f.ends["plan"].GitRefusals; !slices.Equal(got, want) {
		t.Errorf("the refused git requests = %+v, want %+v", got, want)
	}

	if strings.Contains(cfg.messages.String(), "acme/other") {
		t.Errorf("the log of the launcher holds the variable: %q", cfg.messages.String())
	}
}

func TestVariablesNeedFileSetVersion(t *testing.T) {
	t.Parallel()

	f := newFake(tofuPlanStep())
	giveVariables(f, nil)
	f.version = runner.AssignmentVersion
	asked := false
	f.variables = func() *session.Response {
		asked = true

		return refusal(400, protocol.ErrorInvalid)
	}

	wantExit(t, config(t, f), launcher.ExitOK)
	if asked || len(f.begun) != 0 || f.finish == nil || f.finish.Succeeded ||
		!strings.Contains(f.finish.Message, "cannot have run variables") {
		t.Errorf(
			"asked %t, steps %q, finish %+v, want a refusal before the first request for variables",
			asked,
			f.begun,
			f.finish,
		)
	}
}
