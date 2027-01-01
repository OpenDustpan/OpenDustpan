package runnerapi_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/audit"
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
			ChangesResources: changes, CountResources: false, Outputs: nil, TakesValues: false,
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

	state, zero, two := strings.Repeat("0a", 32), int64(0), int64(2)

	for name, left := range map[string]*protocol.ResourcesLeft{
		"no count": nil, "zero": {Count: &zero, State: state}, "two": {Count: &two, State: state},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newSessionEnv(t, backends()[0])
			l := s.launch()
			s.jobs.endPlan()
			l.expect(t, "finish", l.post(
				protocol.PathSessionFinish,
				protocol.Finish{
					Succeeded:     true,
					Message:       "",
					ResourcesLeft: left,
					LeaseLost:     false,
					UnstoredState: nil,
				},
			), http.StatusNoContent, "")

			got := s.claimer.outcome.Load()
			if got == nil || (got.ResourcesLeft == nil) != (left == nil) ||
				left != nil && *got.ResourcesLeft != (job.ResourceCount{Resources: *left.Count, State: left.State}) {
				t.Fatalf("outcome = %+v, want the count of the launcher", got)
			}
		})
	}
}

// TestFinishReportsLostLease checks the signed finish while the server
// still has a live claim. An ordinary exit does not clear the report.
func TestFinishReportsLostLease(t *testing.T) {
	t.Parallel()

	for name, success := range map[string]bool{"success": true, "failure": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newSessionEnv(t, backends()[0])
			l := s.launch()
			s.jobs.endPlan()
			l.expect(t, "finish", l.post(protocol.PathSessionFinish, protocol.Finish{
				Succeeded: success, Message: "", ResourcesLeft: nil, LeaseLost: true,
				UnstoredState: nil,
			}), http.StatusNoContent, "")

			got := s.claimer.outcome.Load()
			if got == nil || !got.LeaseLost || got.Succeeded != success {
				t.Fatalf("outcome = %+v, want the reported loss and success %t", got, success)
			}
		})
	}
}

// TestFinishRefusesABadCount proves that the session layer refuses a count that no
// launcher sends, before it asks the claimer.
func TestFinishRefusesABadCount(t *testing.T) {
	t.Parallel()

	state, zero, below := strings.Repeat("0a", 32), int64(0), int64(-1)

	for name, left := range map[string]protocol.ResourcesLeft{
		"a count below 0": {Count: &below, State: state},
		"no number":       {Count: nil, State: state},
		"no state":        {Count: &zero, State: ""},
		"a short name":    {Count: &zero, State: state[2:]},
		"a long name":     {Count: &zero, State: state + "0a"},
		"a line end":      {Count: &zero, State: state + "\n"},
		"upper case":      {Count: &zero, State: strings.ToUpper(state)},
		"no hexadecimal":  {Count: &zero, State: strings.Repeat("zz", 32)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnvWith(t, backends()[0], func(*runnerapi.Config) {})
			l := s.launch()
			s.jobs.endPlan()
			l.expect(t, "finish", l.post(
				protocol.PathSessionFinish,
				protocol.Finish{
					Succeeded:     true,
					Message:       "",
					ResourcesLeft: &left,
					LeaseLost:     false,
					UnstoredState: nil,
				},
			),
				http.StatusBadRequest, protocol.ErrorInvalid)

			if n := s.claimer.finished.Load(); n != 0 {
				t.Errorf("the refused finish reached the claimer %d times", n)
			}

			if entries := log.entriesOf("runner.finish.refused"); len(entries) != 1 ||
				entries[0].Outcome != audit.OutcomeDenied {
				t.Errorf("audit entries = %+v, want one denied finish", entries)
			}
		})
	}
}
