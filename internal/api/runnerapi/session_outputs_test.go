package runnerapi_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestOutputsNeededByALaterPhase checks the needed flag of the declared
// outputs of a step: a plan-apply output is needed when a later phase of the
// job is an apply phase. An output of another kind, and an output with no
// later apply phase, are not needed.
func TestOutputsNeededByALaterPhase(t *testing.T) {
	t.Parallel()

	planStep := func(kind job.OutputKind) job.Step {
		return job.Step{
			Name: "plan", Role: job.RoleTool, Phase: job.PhasePlan, Args: []string{"tofu", "plan"}, Env: nil,
			Dir: "", Timeout: 0, AllowFailure: false, ChangesResources: false,
			Outputs: []job.Output{job.FileOutput(kind, "tfplan")},
		}
	}
	applyStep := job.Step{
		Name: "apply", Role: job.RoleTool, Phase: job.PhaseApply, Args: []string{"tofu", "apply"}, Env: nil,
		Dir: "", Timeout: 0, AllowFailure: false, ChangesResources: true,
		Outputs: []job.Output{job.FileOutput(job.OutputPlanApply, "tfplan")},
	}
	phase := func(kind job.PhaseKind) job.Phase {
		return job.Phase{
			Kind: kind, Operation: "", Claims: 0, Executor: "", Steps: nil, StateVersion: "", Plan: nil,
			Gates: nil, Approvals: nil, StartedAt: time.Time{}, FinishedAt: time.Time{},
			ProxyLogs: nil, Refusals: nil,
			Waits:      0,
			HeldToken:  0,
			Decision:   nil,
			Earlier:    nil,
			ReportedAt: time.Time{},
		}
	}

	planThenApply := []job.Phase{phase(job.PhasePlan), phase(job.PhaseApply)}
	planOnly := []job.Phase{phase(job.PhasePlan)}

	cases := []struct {
		name    string
		steps   []job.Step
		kind    job.PhaseKind
		phases  []job.Phase
		current int
		needed  bool
	}{
		{
			"a plan-apply output of the plan phase of a plan-then-apply job",
			[]job.Step{planStep(job.OutputPlanApply)},
			job.PhasePlan, planThenApply, 0, true,
		},
		{
			"a plan-apply output of the plan phase of a plan-only job",
			[]job.Step{planStep(job.OutputPlanApply)},
			job.PhasePlan, planOnly, 0, false,
		},
		{
			"a plan-display output of the plan phase of a plan-then-apply job",
			[]job.Step{planStep(job.OutputPlanDisplay)},
			job.PhasePlan, planThenApply, 0, false,
		},
		{
			"a plan-apply output of the apply phase itself",
			[]job.Step{applyStep},
			job.PhaseApply, planThenApply, 1, false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			steps := runnerapi.OutputStepsOf(tc.steps, tc.kind, tc.phases, tc.current)
			if len(steps) != 1 || len(steps[0].Outputs) != 1 {
				t.Fatalf("steps = %+v, want one step with one output", steps)
			}

			if got := steps[0].Outputs[0].Needed; got != tc.needed {
				t.Fatalf("needed = %t, want %t", got, tc.needed)
			}
		})
	}
}

// TestAssignmentHoldsTheProgramOfAnOutput checks that the program of an output
// reaches the launcher as the job names it.
func TestAssignmentHoldsTheProgramOfAnOutput(t *testing.T) {
	t.Parallel()

	args := []string{"tofu", "show", "-json", "tfplan"}
	steps := runnerapi.OutputStepsOf([]job.Step{{
		Name: "plan", Role: job.RoleTool, Phase: job.PhasePlan, Args: []string{"tofu", "plan"}, Env: nil,
		Dir: "", Timeout: 0, AllowFailure: false, ChangesResources: false,
		Outputs: []job.Output{job.ProgramOutput(args)},
	}}, job.PhasePlan, nil, 0)

	if len(steps) != 1 || len(steps[0].Outputs) != 1 || !slices.Equal(steps[0].Outputs[0].Args, args) {
		t.Fatalf("steps = %+v, want one output with the program %v", steps, args)
	}
}

// TestOldFormRefusesStandardOutput uses the output fields and the empty-path
// check of the launcher before it knew the standardOutput member.
func TestOldFormRefusesStandardOutput(t *testing.T) {
	t.Parallel()
	steps := runnerapi.OutputStepsOf([]job.Step{
		{
			Name:  "preview",
			Role:  job.RoleTool,
			Phase: job.PhasePlan,
			Args: []string{
				"pulumi",
				"preview",
				"--non-interactive",
				"--stack=acme/web/dev",
				"--json",
				"--show-sames",
				"--show-replacement-steps",
			},
			Env:              nil,
			Dir:              "",
			Timeout:          0,
			AllowFailure:     false,
			ChangesResources: false,
			Outputs:          []job.Output{job.StandardOutput()},
		},
	}, job.PhasePlan, nil, 0)
	var a protocol.Assignment
	a.Steps, a.Tool, a.Phase, a.Namespace, a.Unit = steps, "pulumi", "plan", "acme", "pulumi:acme/web/dev"
	data, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	var current protocol.Assignment
	err = json.Unmarshal(data, &current)
	if err != nil || current.CheckDisplay() != nil || !current.Steps[0].Outputs[0].StandardOutput {
		t.Fatalf("new assignment: %v", err)
	}
	type oldOutput struct {
		Kind   string   `json:"kind"`
		Path   string   `json:"path"`
		Args   []string `json:"args,omitempty"`
		Needed bool     `json:"needed,omitempty"`
	}
	type oldStep struct {
		Outputs []oldOutput `json:"outputs"`
	}
	var old struct {
		Steps []oldStep `json:"steps"`
	}
	if err := json.Unmarshal(data, &old); err != nil {
		t.Fatal(err)
	}
	o := old.Steps[0].Outputs[0]
	if o.Kind != "plan-display" || len(o.Args) != 0 || job.ValidOutputPath(o.Path) {
		t.Fatal("the old launcher could start the preview")
	}
}
