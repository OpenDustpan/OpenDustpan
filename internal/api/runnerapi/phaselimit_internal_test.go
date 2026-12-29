package runnerapi

import (
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
)

// TestPhaseTimeLimit gives a job another limit for each phase. Each phase gets its own one,
// and a phase that the job does not have gets none.
func TestPhaseTimeLimit(t *testing.T) {
	t.Parallel()

	x, err := job.NewExecution(job.DefaultOrigin(), map[job.PhaseKind]time.Duration{
		job.PhasePlan: 10 * time.Minute, job.PhaseApply: 20 * time.Minute,
	}, job.ProfileOrigin("prf-1", 1, "sha256:"+strings.Repeat("0a", 32)))
	if err != nil {
		t.Fatal(err)
	}

	var j job.Job

	j.Spec = j.Spec.WithExecution(x)
	j.Phases = make([]job.Phase, 2)
	j.Phases[0].Kind, j.Phases[1].Kind = job.PhasePlan, job.PhaseApply

	for phase, want := range map[int]time.Duration{0: 10 * time.Minute, 1: 20 * time.Minute, -1: 0, 2: 0} {
		if got := phaseTimeLimit(&j, phase); got != want {
			t.Errorf("phase %d: limit = %v, want %v", phase, got, want)
		}
	}
}
