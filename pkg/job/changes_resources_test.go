package job_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
)

// TestJobChangesResources proves that only a job that plans, and a write-back whose
// phases all deliver, need no part of the server that an apply needs.
func TestJobChangesResources(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		executor job.ExecutorKind
		op       job.Operation
		phases   []job.PhaseKind
		want     bool
	}{
		"plan":                              {job.ExecutorRunner, job.OperationPlan, []job.PhaseKind{job.PhasePlan}, false},
		"apply":                             {job.ExecutorRunner, job.OperationApply, []job.PhaseKind{job.PhasePlan, job.PhaseApply}, true},
		"write-back":                        {job.ExecutorWriteBack, job.OperationApply, []job.PhaseKind{job.PhaseDeliver}, false},
		"write-back with an apply phase":    {job.ExecutorWriteBack, job.OperationApply, []job.PhaseKind{job.PhaseApply}, true},
		"write-back with one more phase":    {job.ExecutorWriteBack, job.OperationPlan, []job.PhaseKind{job.PhaseDeliver, job.PhaseApply}, true},
		"write-back with an unknown phase":  {job.ExecutorWriteBack, job.OperationPlan, []job.PhaseKind{"other"}, true},
		"plan with an apply phase":          {job.ExecutorRunner, job.OperationPlan, []job.PhaseKind{job.PhaseApply}, true},
		"apply with a deliver phase":        {job.ExecutorRunner, job.OperationApply, []job.PhaseKind{job.PhaseDeliver}, true},
		"an unknown executor and one apply": {"other", job.OperationApply, []job.PhaseKind{job.PhaseDeliver}, true},
		"plan with a deliver phase":         {job.ExecutorRunner, job.OperationPlan, []job.PhaseKind{job.PhaseDeliver}, true},
		"an unknown executor and one deliver phase": {
			"other", job.OperationPlan, []job.PhaseKind{job.PhaseDeliver}, true,
		},
	} {
		var j job.Job

		j.Spec.Executor, j.Spec.Operation = tc.executor, tc.op

		for _, kind := range tc.phases {
			var p job.Phase

			p.Kind = kind
			j.Phases = append(j.Phases, p)
		}

		if got := j.ChangesResources(); got != tc.want {
			t.Errorf("%s: ChangesResources = %t, want %t", name, got, tc.want)
		}
	}
}
