package job_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
)

// planStep returns a valid step of the plan phase.
func planStep(name string) job.Step {
	return job.Step{
		Name: name, Role: job.RoleTool, Phase: job.PhasePlan, Args: []string{"tofu", "plan", "-out", "plan.bin"},
		Env: map[string]string{"TF_IN_AUTOMATION": "1"}, Dir: "", Timeout: 0, AllowFailure: false,
		ChangesResources: false, Outputs: []job.Output{{Kind: job.OutputPlanApply, Path: "plan.bin", Args: nil}},
	}
}

func TestValidateSteps(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		change func(s []job.Step) []job.Step
		ok     bool
	}{
		{"valid", func(s []job.Step) []job.Step { return s }, true},
		{"no step", func([]job.Step) []job.Step { return nil }, false},
		{"too many steps", func([]job.Step) []job.Step {
			out := make([]job.Step, job.MaxSteps+1)
			for i := range out {
				out[i] = planStep("s" + strings.Repeat("a", i%10) + string(rune('a'+i%26)) + itoa(i))
			}

			return out
		}, false},
		{"duplicate name", func(s []job.Step) []job.Step { return append(s, planStep("plan")) }, false},
		{"upper case name", func(s []job.Step) []job.Step { s[0].Name = "Plan"; return s }, false},
		{"name ends with dash", func(s []job.Step) []job.Step { s[0].Name = "plan-"; return s }, false},
		{
			"long name",
			func(s []job.Step) []job.Step { s[0].Name = strings.Repeat("a", job.MaxStepName+1); return s },
			false,
		},
		{"unknown role", func(s []job.Step) []job.Step { s[0].Role = "script"; return s }, false},
		{"deliver phase", func(s []job.Step) []job.Step { s[0].Phase = job.PhaseDeliver; return s }, false},
		{
			"plan step changes resources",
			func(s []job.Step) []job.Step { s[0].ChangesResources = true; return s },
			false,
		},
		{"apply step changes resources", func(s []job.Step) []job.Step {
			s[0].Phase, s[0].ChangesResources = job.PhaseApply, true
			return s
		}, true},
		{"no argument", func(s []job.Step) []job.Step { s[0].Args = nil; return s }, false},
		{"empty program", func(s []job.Step) []job.Step { s[0].Args = []string{""}; return s }, false},
		{"relative program path", func(s []job.Step) []job.Step { s[0].Args[0] = "bin/tofu"; return s }, false},
		{
			"unclean absolute program",
			func(s []job.Step) []job.Step { s[0].Args[0] = "/usr/../bin/tofu"; return s },
			false,
		},
		{"absolute program", func(s []job.Step) []job.Step { s[0].Args[0] = "/usr/bin/tofu"; return s }, true},
		{"NUL in argument", func(s []job.Step) []job.Step { s[0].Args[1] = "pl\x00an"; return s }, false},
		{"shell text stays one argument", func(s []job.Step) []job.Step {
			s[0].Args = []string{"echo", "$HOME; rm -rf /"}
			return s
		}, true},
		{"too many arguments", func(s []job.Step) []job.Step {
			s[0].Args = append([]string{"tofu"}, make([]string, job.MaxArgs)...)
			return s
		}, false},
		{"arguments too large", func(s []job.Step) []job.Step {
			s[0].Args = []string{"tofu", strings.Repeat("a", job.MaxArgsBytes)}
			return s
		}, false},
		{
			"bad variable name",
			func(s []job.Step) []job.Step { s[0].Env = map[string]string{"1X": "a"}; return s },
			false,
		},
		{
			"reserved variable",
			func(s []job.Step) []job.Step { s[0].Env = map[string]string{"DUSTPAN_JOB_ID": "a"}; return s },
			false,
		},
		{"reserved variable lower case", func(s []job.Step) []job.Step {
			s[0].Env = map[string]string{"dustpan_job": "a"}
			return s
		}, false},
		{
			"NUL in variable",
			func(s []job.Step) []job.Step { s[0].Env = map[string]string{"A": "\x00"}; return s },
			false,
		},
		{"credential variable", func(s []job.Step) []job.Step {
			s[0].Env = map[string]string{"PULUMI_ACCESS_TOKEN": "pul-1"}
			return s
		}, false},
		{"credential variable prefix", func(s []job.Step) []job.Step {
			s[0].Env = map[string]string{"TF_TOKEN_app_example_com": "t"}
			return s
		}, false},
		{"credential variable suffix", func(s []job.Step) []job.Step {
			s[0].Env = map[string]string{"db_password": "p"}
			return s
		}, false},
		{"absolute directory", func(s []job.Step) []job.Step { s[0].Dir = "/etc"; return s }, false},
		{"directory leaves source", func(s []job.Step) []job.Step { s[0].Dir = "../other"; return s }, false},
		{"unclean directory", func(s []job.Step) []job.Step { s[0].Dir = "a/../b"; return s }, false},
		{"sub directory", func(s []job.Step) []job.Step { s[0].Dir = "modules/net"; return s }, true},
		{"negative timeout", func(s []job.Step) []job.Step { s[0].Timeout = -time.Second; return s }, false},
		{
			"timeout above limit",
			func(s []job.Step) []job.Step { s[0].Timeout = job.MaxStepTimeout + 1; return s },
			false,
		},
		{"unknown output", func(s []job.Step) []job.Step { s[0].Outputs[0].Kind = "state"; return s }, false},
		{
			"output leaves source",
			func(s []job.Step) []job.Step { s[0].Outputs[0].Path = "../plan.bin"; return s },
			false,
		},
		{
			"output of a program",
			func(s []job.Step) []job.Step { s[0].Outputs[0] = program("tofu", "show"); return s },
			true,
		},
		{"output of a program with a path", func(s []job.Step) []job.Step {
			s[0].Outputs[0] = program("tofu")
			s[0].Outputs[0].Path = "plan.json"

			return s
		}, false},
		{"plan to apply from a program", func(s []job.Step) []job.Step {
			s[0].Outputs[0] = program("tofu")
			s[0].Outputs[0].Kind = job.OutputPlanApply

			return s
		}, false},
		{
			"output of a relative program",
			func(s []job.Step) []job.Step { s[0].Outputs[0] = program("./tofu"); return s },
			false,
		},
		{
			"output of a program with a NUL byte",
			func(s []job.Step) []job.Step { s[0].Outputs[0] = program("tofu", "a\x00b"); return s },
			false,
		},
		{"output of a program above the bound of all arguments", func(s []job.Step) []job.Step {
			s[0].Outputs[0] = program("tofu", strings.Repeat("a", job.MaxArgsBytes-10))

			return s
		}, false},
		{"empty output path", func(s []job.Step) []job.Step { s[0].Outputs[0].Path = ""; return s }, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := job.ValidateSteps(tt.change([]job.Step{planStep("plan")}))
			if tt.ok && err != nil {
				t.Fatalf("ValidateSteps() = %v, want nil", err)
			}

			if !tt.ok && !errors.Is(err, job.ErrInvalid) {
				t.Fatalf("ValidateSteps() = %v, want ErrInvalid", err)
			}
		})
	}
}

// largeStep returns a step whose arguments are above the byte bound.
func largeStep() job.Step {
	s := planStep("plan")
	s.Args = []string{"tofu", strings.Repeat("a", job.MaxArgsBytes)}

	return s
}

// TestValidateStepName checks the name rule of one step.
func TestValidateStepName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		want bool
	}{
		{"plan", true},
		{"apply-1", true},
		{"", false},
		{"Plan", false},
		{"plan-", false},
		{"-plan", false},
		{"foo_bar", false},
		{strings.Repeat("a", job.MaxStepName+1), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := job.ValidateStepName(tt.name)
			if (err == nil) != tt.want || (!tt.want && !errors.Is(err, job.ErrInvalid)) {
				t.Fatalf("ValidateStepName(%q) = %v, want valid %t", tt.name, err, tt.want)
			}
		})
	}
}

// TestValidateStepArgs checks the argument rule of one step.
func TestValidateStepArgs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		want bool
	}{
		{"bare program", []string{"tofu", "plan"}, true},
		{"absolute program", []string{"/usr/bin/tofu"}, true},
		{"no argument", nil, false},
		{"empty program", []string{""}, false},
		{"relative program", []string{"bin/tofu"}, false},
		{"unclean absolute program", []string{"/usr/../bin/tofu"}, false},
		{"NUL byte", []string{"tofu", "a\x00b"}, false},
		{"too many arguments", append([]string{"tofu"}, make([]string, job.MaxArgs)...), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := job.ValidateStepArgs(tt.args)
			if (err == nil) != tt.want || (!tt.want && !errors.Is(err, job.ErrInvalid)) {
				t.Fatalf("ValidateStepArgs = %v, want valid %t", err, tt.want)
			}
		})
	}
}

// TestValidateStepSet checks the rules across the steps of one job.
func TestValidateStepSet(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		steps []job.Step
		want  bool
	}{
		{"one step", []job.Step{planStep("plan")}, true},
		{"no step", nil, false},
		{"too many steps", make([]job.Step, job.MaxSteps+1), false},
		{"duplicate name", []job.Step{planStep("plan"), planStep("plan")}, false},
		{
			"too many bytes",
			[]job.Step{largeStep()},
			false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := job.ValidateStepSet(tt.steps)
			if (err == nil) != tt.want || (!tt.want && !errors.Is(err, job.ErrInvalid)) {
				t.Fatalf("ValidateStepSet = %v, want valid %t", err, tt.want)
			}
		})
	}
}

func TestIsCredentialEnv(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		want bool
	}{
		{"PULUMI_ACCESS_TOKEN", true},
		{"pulumi_access_token", true},
		{"TF_TOKEN_app_terraform_io", true},
		{"TF_HTTP_PASSWORD", true},
		{"AWS_SECRET_ACCESS_KEY", true},
		{"AWS_SESSION_TOKEN", true},
		{"ARM_CLIENT_SECRET", true},
		{"TF_VAR_db_password", true},
		{"MY_API_KEY", true},
		{"TF_IN_AUTOMATION", false},
		{"AWS_REGION", false},
		{"PULUMI_SKIP_UPDATE_CHECK", false},
		{"TOKENIZER_MODE", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := job.IsCredentialEnv(tt.name); got != tt.want {
				t.Fatalf("IsCredentialEnv(%q) = %t, want %t", tt.name, got, tt.want)
			}
		})
	}
}

func TestMarkCustomSteps(t *testing.T) {
	t.Parallel()

	in := []job.Step{planStep("plan"), planStep("apply"), planStep("notify")}
	in[0].ChangesResources = true
	in[1].Phase = job.PhaseApply
	in[2].Phase = job.PhaseApply

	got := job.MarkCustomSteps(in)
	want := []bool{false, true, true}

	for i := range got {
		if got[i].ChangesResources != want[i] {
			t.Errorf("step %q ChangesResources = %t, want %t", got[i].Name, got[i].ChangesResources, want[i])
		}
	}

	if !in[0].ChangesResources {
		t.Fatal("MarkCustomSteps changed its input")
	}
}

func TestValidateEdits(t *testing.T) {
	t.Parallel()

	editable := func(p string) bool {
		return strings.HasSuffix(p, ".tfvars.json") || strings.HasSuffix(p, ".yml")
	}
	edit := func(p string) job.FileEdit {
		return job.FileEdit{Path: p, Keys: map[string][]byte{"size": []byte(`"large"`)}}
	}

	tests := []struct {
		name  string
		dir   string
		edits []job.FileEdit
		ok    bool
	}{
		{"valid", "network", []job.FileEdit{edit("prod.tfvars.json")}, true},
		{"no edit", "network", nil, false},
		{"not a config file", "network", []job.FileEdit{edit("main.tf")}, false},
		{"leaves the directory", "network", []job.FileEdit{edit("../dns/prod.tfvars.json")}, false},
		{"absolute path", "network", []job.FileEdit{edit("/prod.tfvars.json")}, false},
		{"unclean path", "network", []job.FileEdit{edit("a/../prod.tfvars.json")}, false},
		{"CI workflow", "", []job.FileEdit{edit(".github/workflows/apply.yml")}, false},
		{"GitLab CI file", "", []job.FileEdit{edit(".gitlab-ci.yml")}, false},
		{"code directory in CI configuration", ".github", []job.FileEdit{edit("x.yml")}, false},
		{"CI workflow in another case", "", []job.FileEdit{edit(".GitHub/workflows/apply.yml")}, false},
		{"GitLab CI file in another case", "", []job.FileEdit{edit(".GitLab-CI.yml")}, false},
		{"code directory in CI configuration, upper case", ".GITHUB", []job.FileEdit{edit("x.yml")}, false},
		{"a name that only starts like CI", "network", []job.FileEdit{edit(".githubber.yml")}, true},
		{"same file twice", "network", []job.FileEdit{edit("a.tfvars.json"), edit("a.tfvars.json")}, false},
		{"no key", "network", []job.FileEdit{{Path: "a.tfvars.json", Keys: nil}}, false},
		{"empty key path", "network", []job.FileEdit{{
			Path: "a.tfvars.json", Keys: map[string][]byte{"": []byte("1")},
		}}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := job.ValidateEdits(tt.dir, tt.edits, editable)
			if tt.ok && err != nil {
				t.Fatalf("ValidateEdits() = %v, want nil", err)
			}

			if !tt.ok && !errors.Is(err, job.ErrInvalid) {
				t.Fatalf("ValidateEdits() = %v, want ErrInvalid", err)
			}
		})
	}
}

// TestLogVersionOf proves that the lookup finds the current version of a step
// and its earlier versions, and no version of another step or another job.
func TestLogVersionOf(t *testing.T) {
	t.Parallel()

	// The literals name no field on purpose: exhaustruct requires every field
	// of a struct literal, and these tests need only the ID and the version.
	var old, cur, other, proxyLog job.LogRef
	old.ID, old.Version = "jlv-old", 1
	cur.ID, cur.Version = "jlv-cur", 2
	other.ID, other.Version = "jlv-other", 1
	proxyLog.ID, proxyLog.Version = "jlv-proxy", 1

	var planStep, applyStep job.StepRecord
	planStep.Name, planStep.Log, planStep.Earlier = "plan", &cur, []job.LogRef{old}
	applyStep.Name, applyStep.Log = "apply", &other

	var planPhase, applyPhase job.Phase
	planPhase.Steps = []job.StepRecord{planStep}

	var noChunk, proxied job.ProxyLog
	proxied.Log = &proxyLog
	planPhase.ProxyLogs = []job.ProxyLog{noChunk, proxied}
	applyPhase.Steps = []job.StepRecord{applyStep}

	var j job.Job
	j.Phases = []job.Phase{planPhase, applyPhase}

	tests := []struct {
		name    string
		version string
		want    string
	}{
		{"current version", "jlv-cur", "jlv-cur"},
		{"earlier version", "jlv-old", "jlv-old"},
		{"version of another step", "jlv-other", "jlv-other"},
		{"proxy log", "jlv-proxy", "jlv-proxy"},
		{"no such version", "jlv-missing", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := job.LogVersionOf(&j, tt.version)
			if tt.want == "" {
				if got != nil {
					t.Fatalf("LogVersionOf(%q) = %q, want nil", tt.version, got.ID)
				}

				return
			}

			if got == nil || got.ID != tt.want {
				t.Fatalf("LogVersionOf(%q) = %v, want %q", tt.version, got, tt.want)
			}
		})
	}
}

// itoa formats n for the test step names.
func itoa(n int) string {
	const digits = "0123456789"
	if n < 10 {
		return digits[n : n+1]
	}

	return itoa(n/10) + digits[n%10:n%10+1]
}

// TestParseCleanupMode checks the allowlist of the cleanup modes: each value
// that the launcher never sends, also the empty value, is ErrInvalid.
//
// Removal test: let the default case return the value, and each bad row
// passes.
func TestParseCleanupMode(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   string
		want job.CleanupMode
		ok   bool
	}{
		{"pid1", job.CleanupPID1, true},
		{"subreaper", job.CleanupSubreaper, true},
		{"process-group", job.CleanupProcessGroup, true},
		{"", "", false},
		{"PID1", "", false},
		{"cgroup", "", false},
		{"pid1 ", "", false},
		{strings.Repeat("a", 4096), "", false},
	}

	for _, tt := range tests {
		got, err := job.ParseCleanupMode(tt.in)
		if tt.ok != (err == nil) || got != tt.want || (!tt.ok && !errors.Is(err, job.ErrInvalid)) {
			t.Fatalf("ParseCleanupMode(%.20q) = %q, %v; want %q, ok %t", tt.in, got, err, tt.want, tt.ok)
		}
	}
}

// TestParseSweepFailure checks the allowlist of the sweep failures. The empty
// value is allowed: it means that the sweep succeeded.
func TestParseSweepFailure(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   string
		want job.SweepFailure
		ok   bool
	}{
		{"", job.SweepFailureNone, true},
		{"subreaper", job.SweepFailureSubreaper, true},
		{"survivor", job.SweepFailureSurvivor, true},
		{"cap-rounds", job.SweepFailureCapRounds, true},
		{"cap-time", job.SweepFailureCapTime, true},
		{"proc", job.SweepFailureProc, true},
		{"helper", job.SweepFailureHelper, true},
		{"ok", "", false},
		{"Survivor", "", false},
		{"survivor ", "", false},
		{"cap", "", false},
		{strings.Repeat("a", 4096), "", false},
	}

	for _, tt := range tests {
		got, err := job.ParseSweepFailure(tt.in)
		if tt.ok != (err == nil) || got != tt.want || (!tt.ok && !errors.Is(err, job.ErrInvalid)) {
			t.Fatalf("ParseSweepFailure(%.20q) = %q, %v; want %q, ok %t", tt.in, got, err, tt.want, tt.ok)
		}
	}
}

// program returns an output that the program args writes.
func program(args ...string) job.Output {
	return job.Output{Kind: job.OutputPlanDisplay, Path: "", Args: args}
}
