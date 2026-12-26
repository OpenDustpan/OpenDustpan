package runnerapi_test

import (
	"net/http"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestCountAfterDestroy proves that the assignment asks for a count only after the last
// tool step that changes resources in the apply phase of a destroy.
func TestCountAfterDestroy(t *testing.T) {
	t.Parallel()

	step := func(name string, role job.StepRole, changes bool) protocol.Step {
		return protocol.Step{
			Name: name, Role: string(role), Args: nil, Env: nil, Dir: "", Timeout: 0, AllowFailure: false,
			ChangesResources: changes, CountResources: false, Outputs: nil,
		}
	}

	steps := func() []protocol.Step {
		return []protocol.Step{
			step("init", job.RoleTool, false), step("first", job.RoleTool, true), step("second", job.RoleTool, true),
			step("hook", job.RoleHook, true), step("after", job.RoleTool, false),
		}
	}

	for name, tc := range map[string]struct {
		op   job.Operation
		kind job.PhaseKind
		want []string
	}{
		"a destroy":                   {job.OperationDestroy, job.PhaseApply, []string{"second"}},
		"the plan phase of a destroy": {job.OperationDestroy, job.PhasePlan, nil},
		"an apply":                    {job.OperationApply, job.PhaseApply, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if got := runnerapi.CountedSteps(steps(), tc.op, tc.kind); !slices.Equal(got, tc.want) {
				t.Fatalf("steps with a count = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestFinishCarriesTheCount proves that the count of the launcher reaches the claimer,
// and that no count is different from 0.
func TestFinishCarriesTheCount(t *testing.T) {
	t.Parallel()

	zero, two := int64(0), int64(2)

	for name, left := range map[string]*int64{"no count": nil, "zero": &zero, "two": &two} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newSessionEnv(t, backends()[0])
			l := s.launch()
			s.jobs.endPlan()
			l.expect(t, "finish", l.post(protocol.PathSessionFinish,
				protocol.Finish{Succeeded: true, Message: "", ResourcesLeft: left}), http.StatusNoContent, "")

			got := s.claimer.outcome.Load()
			if got == nil || (got.ResourcesLeft == nil) != (left == nil) || left != nil && *got.ResourcesLeft != *left {
				t.Fatalf("outcome = %+v, want the count of the launcher", got)
			}
		})
	}
}
