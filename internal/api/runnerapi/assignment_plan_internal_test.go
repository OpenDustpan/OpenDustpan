package runnerapi

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
)

// TestAssignmentPlanOnlyForAnApplyPhase proves that a phase that is not an
// apply phase gets no plan, also when an earlier phase of the job stored one:
// a second plan phase after an apply phase reads no plan of the first one.
func TestAssignmentPlanOnlyForAnApplyPhase(t *testing.T) {
	t.Parallel()

	var part job.PlanPart
	part.Kind, part.Size, part.SHA256 = job.OutputPlanApply, 3, "abc"

	var stored job.PlanRef
	stored.ID, stored.Parts = "pln-first", []job.PlanPart{part}

	var plan, apply, second job.Phase
	plan.Kind, plan.Plan = job.PhasePlan, &stored
	apply.Kind = job.PhaseApply
	second.Kind = job.PhasePlan

	var j job.Job
	j.Phases = []job.Phase{plan, apply, second}

	if got := assignmentPlan(&j, job.PhaseApply, 1); got == nil || got.ID != "pln-first" {
		t.Fatalf("plan of the apply phase = %+v, want pln-first", got)
	}

	if got := assignmentPlan(&j, job.PhasePlan, 2); got != nil {
		t.Fatalf("plan of the second plan phase = %+v, want none", got)
	}
}
