package job_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
)

// TestNewestPlanID proves that the newest plan phase alone names the plan of
// the apply.
func TestNewestPlanID(t *testing.T) {
	t.Parallel()

	phase := func(kind job.PhaseKind, plan string) job.Phase {
		var p job.Phase

		p.Kind = kind

		if plan != "" {
			var ref job.PlanRef

			ref.ID = plan
			p.Plan = &ref
		}

		return p
	}

	var emptyID job.PlanRef

	noID := phase(job.PhasePlan, "")
	noID.Plan = &emptyID

	const first, second = "pln-1", "pln-2"

	cases := map[string]struct {
		phases  []job.Phase
		current int
		want    string
	}{
		"no phase":                {nil, 0, ""},
		"no plan phase":           {[]job.Phase{phase(job.PhaseApply, "")}, 0, ""},
		"before the first phase":  {[]job.Phase{phase(job.PhasePlan, first)}, -1, ""},
		"the plan phase":          {[]job.Phase{phase(job.PhasePlan, first)}, 0, first},
		"the apply after it":      {[]job.Phase{phase(job.PhasePlan, first), phase(job.PhaseApply, "")}, 1, first},
		"a job that ended":        {[]job.Phase{phase(job.PhasePlan, first), phase(job.PhaseApply, "")}, 2, first},
		"the newest of two":       {[]job.Phase{phase(job.PhasePlan, first), phase(job.PhasePlan, second)}, 1, second},
		"a later plan phase":      {[]job.Phase{phase(job.PhasePlan, first), phase(job.PhasePlan, second)}, 0, first},
		"the newest has no plan":  {[]job.Phase{phase(job.PhasePlan, first), phase(job.PhasePlan, "")}, 1, ""},
		"the newest plan is bare": {[]job.Phase{phase(job.PhasePlan, first), noID}, 1, ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var j job.Job

			j.Phases, j.Current = tc.phases, tc.current

			if got := j.NewestPlanID(); got != tc.want {
				t.Fatalf("NewestPlanID = %q, want %q", got, tc.want)
			}
		})
	}
}
