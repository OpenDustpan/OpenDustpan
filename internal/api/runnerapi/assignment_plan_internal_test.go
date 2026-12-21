package runnerapi

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// testHash is a valid SHA-256 in lowercase hex.
const testHash = "abababababababababababababababababababababababababababababababab"

// validStoredPlan returns a stored plan that checkStoredPlan accepts.
func validStoredPlan() *job.PlanRef {
	var display, apply job.PlanPart

	display.Kind, display.Size, display.SHA256 = job.OutputPlanDisplay, 3, testHash
	apply.Kind, apply.Size, apply.SHA256 = job.OutputPlanApply, 5, testHash

	var ref job.PlanRef

	ref.ID, ref.Parts = "pln-first", []job.PlanPart{display, apply}

	return &ref
}

// jobWithPhases returns a job whose phases have the kinds, and whose first
// phase holds the plan stored.
func jobWithPhases(stored *job.PlanRef, kinds ...job.PhaseKind) *job.Job {
	var j job.Job

	for _, k := range kinds {
		var p job.Phase

		p.Kind = k
		j.Phases = append(j.Phases, p)
	}

	j.Phases[0].Plan = stored

	return &j
}

// TestAssignmentPlanOnlyForAnApplyPhase proves that only an apply phase right
// after a plan phase applies a plan. A second plan phase, and an apply phase
// after another apply phase, never get the plan of an older plan phase.
func TestAssignmentPlanOnlyForAnApplyPhase(t *testing.T) {
	t.Parallel()

	j := jobWithPhases(validStoredPlan(), job.PhasePlan, job.PhaseApply, job.PhasePlan, job.PhaseApply,
		job.PhaseApply, job.PhasePlan, job.PhasePlan)

	tests := []struct {
		name  string
		phase int
		want  bool
	}{
		{"the plan phase", 0, false},
		{"the apply phase after the plan phase", 1, true},
		{"a second plan phase", 2, false},
		{"an apply phase after a plan phase that stored no plan", 3, true},
		{"an apply phase after an apply phase", 4, false},
		{"a plan phase right after a plan phase", 6, false},
		{"an index after the last phase", 8, false},
		{"a negative index", -1, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			kind := job.PhaseApply
			if tc.phase >= 0 && tc.phase < len(j.Phases) {
				kind = j.Phases[tc.phase].Kind
			}

			if got := appliesPlan(j, kind, tc.phase); got != tc.want {
				t.Fatalf("appliesPlan(phase %d) = %v, want %v", tc.phase, got, tc.want)
			}

			if !tc.want && kind == job.PhaseApply && planToApply(j, tc.phase) != nil {
				t.Fatalf("planToApply(phase %d) gives the plan of an older plan phase", tc.phase)
			}
		})
	}

	got, err := assignmentPlan(j, 1)
	if err != nil || got.ID != "pln-first" || len(got.Parts) != 2 {
		t.Fatalf("plan of the apply phase = %+v, %v, want pln-first with 2 parts", got, err)
	}

	// The plan phase at index 2 stored no plan, so the apply phase after it
	// fails closed and never takes the plan of the first plan phase.
	if _, err = assignmentPlan(j, 3); !errors.Is(err, job.ErrNoPlan) {
		t.Fatalf("plan of the apply phase after a plan phase with no plan: %v, want ErrNoPlan", err)
	}
}

// TestCheckStoredPlanRefusesAHostilePlan proves the check of the stored plan
// alone: each plan that is missing, redacted or not valid is refused with
// ErrPlanStale, and the error holds no text of the plan.
func TestCheckStoredPlanRefusesAHostilePlan(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(p *job.PlanRef) *job.PlanRef
		code   string
	}{
		{"no plan", func(*job.PlanRef) *job.PlanRef { return nil }, planRefusedMissing},
		{
			"redacted", func(p *job.PlanRef) *job.PlanRef { p.RedactedAt = time.Unix(1, 0); return p },
			planRefusedRedacted,
		},
		{"no prefix", func(p *job.PlanRef) *job.PlanRef { p.ID = "first"; return p }, planRefusedInvalid},
		{"prefix only", func(p *job.PlanRef) *job.PlanRef { p.ID = job.PlanIDPrefix; return p }, planRefusedInvalid},
		{
			"CR LF in the ID",
			func(p *job.PlanRef) *job.PlanRef { p.ID = "pln-a\r\nhostile"; return p },
			planRefusedInvalid,
		},
		{"upper case ID", func(p *job.PlanRef) *job.PlanRef { p.ID = "pln-ABC"; return p }, planRefusedInvalid},
		{
			"long ID", func(p *job.PlanRef) *job.PlanRef { p.ID = "pln-" + strings.Repeat("a", 65); return p },
			planRefusedInvalid,
		},
		{"no parts", func(p *job.PlanRef) *job.PlanRef { p.Parts = nil; return p }, planRefusedInvalid},
		{
			"too many parts", func(p *job.PlanRef) *job.PlanRef {
				for len(p.Parts) <= protocol.MaxPlanParts {
					p.Parts = append(p.Parts, p.Parts[0])
				}

				return p
			}, planRefusedInvalid,
		},
		{"no apply part", func(p *job.PlanRef) *job.PlanRef { p.Parts = p.Parts[:1]; return p }, planRefusedInvalid},
		{
			"two apply parts", func(p *job.PlanRef) *job.PlanRef {
				p.Parts[0].Kind = job.OutputPlanApply

				return p
			}, planRefusedInvalid,
		},
		{"unknown kind", func(p *job.PlanRef) *job.PlanRef { p.Parts[0].Kind = "log"; return p }, planRefusedInvalid},
		{"negative size", func(p *job.PlanRef) *job.PlanRef { p.Parts[1].Size = -1; return p }, planRefusedInvalid},
		{
			"size over the limit", func(p *job.PlanRef) *job.PlanRef {
				p.Parts[1].Size = job.MaxPlanPart + 1

				return p
			}, planRefusedInvalid,
		},
		{"empty hash", func(p *job.PlanRef) *job.PlanRef { p.Parts[1].SHA256 = ""; return p }, planRefusedInvalid},
		{
			"upper case hash", func(p *job.PlanRef) *job.PlanRef {
				p.Parts[1].SHA256 = strings.ToUpper(testHash)

				return p
			}, planRefusedInvalid,
		},
		{
			"CR LF in the hash", func(p *job.PlanRef) *job.PlanRef {
				p.Parts[1].SHA256 = testHash[:62] + "\r\n"

				return p
			}, planRefusedInvalid,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := checkStoredPlan(tc.mutate(validStoredPlan()))

			ref, ok := errors.AsType[*planRefusalError](err)
			if !ok || ref.code != tc.code || !errors.Is(err, job.ErrPlanStale) {
				t.Fatalf("checkStoredPlan = %v, want a refusal %s that wraps ErrPlanStale", err, tc.code)
			}

			if strings.Contains(err.Error(), "hostile") || strings.Contains(err.Error(), testHash[:16]) {
				t.Fatalf("error %q holds text of the plan", err)
			}
		})
	}

	if err := checkStoredPlan(validStoredPlan()); err != nil {
		t.Fatalf("checkStoredPlan(valid plan) = %v, want nil", err)
	}
}

// boundPlanJob returns the job job-1 of unit, whose apply phase names the
// operation op-1, and the session phase of its claim in the namespace acme.
func boundPlanJob(unit identity.Object) (*job.Job, *sessionPhase) {
	j := jobWithPhases(validStoredPlan(), job.PhasePlan, job.PhaseApply)
	j.ID, j.Spec.Unit, j.Phases[1].Operation = "job-1", unit, "op-1"

	sp := new(sessionPhase)
	sp.claim.Job, sp.claim.Phase, sp.claim.Fence = "job-1", 1, namespace.Fence{Namespace: "acme", FailoverVersion: 0}
	sp.pool.Namespace = "acme"

	return j, sp
}

// TestCheckPlanBindingRefusesAnotherJob proves the binding check alone: a job
// that is not the job of the claim, a unit in another namespace, and a phase
// of another operation are refused with ErrClaimLost.
func TestCheckPlanBindingRefusesAnotherJob(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("pulumi", "acme", "web/prod")
	if err != nil {
		t.Fatalf("unit: %v", err)
	}

	other, err := identity.UnitObject("pulumi", "other", "web/prod")
	if err != nil {
		t.Fatalf("unit: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(j *job.Job, sp *sessionPhase)
		code   string
	}{
		{"another job", func(j *job.Job, _ *sessionPhase) { j.ID = "job-2" }, planRefusedJob},
		{
			"a unit of another namespace",
			func(j *job.Job, _ *sessionPhase) { j.Spec.Unit = other },
			planRefusedNamespace,
		},
		{
			"a pool of another namespace", func(_ *job.Job, sp *sessionPhase) { sp.pool.Namespace = "other" },
			planRefusedNamespace,
		},
		{
			"a fence of another namespace",
			func(_ *job.Job, sp *sessionPhase) { sp.claim.Fence.Namespace = "other" }, planRefusedNamespace,
		},
		{
			"another operation",
			func(j *job.Job, _ *sessionPhase) { j.Phases[1].Operation = "op-2" },
			planRefusedOperation,
		},
		{"a phase out of range", func(_ *job.Job, sp *sessionPhase) { sp.claim.Phase = 2 }, planRefusedOperation},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			j, sp := boundPlanJob(unit)
			tc.mutate(j, sp)

			bindErr := checkPlanBinding(j, sp, "op-1")

			ref, ok := errors.AsType[*planRefusalError](bindErr)
			if !ok || ref.code != tc.code || !errors.Is(bindErr, runner.ErrClaimLost) {
				t.Fatalf("checkPlanBinding = %v, want a refusal %s that wraps ErrClaimLost", bindErr, tc.code)
			}
		})
	}

	j, sp := boundPlanJob(unit)
	if err = checkPlanBinding(j, sp, "op-1"); err != nil {
		t.Fatalf("checkPlanBinding(the job of the claim) = %v, want nil", err)
	}
}

// TestPlanOutputPath checks the path that an apply phase gets for a part: the
// one that the steps of the plan phase declare, and none when they declare no
// path or two paths.
func TestPlanOutputPath(t *testing.T) {
	t.Parallel()

	declares := func(phase job.PhaseKind, kind job.OutputKind, path string) job.Step {
		var s job.Step

		s.Phase, s.Outputs = phase, []job.Output{{Kind: kind, Path: path}}

		return s
	}

	tests := []struct {
		name  string
		steps []job.Step
		want  string
	}{
		{"no step", nil, ""},
		{"one step", []job.Step{declares(job.PhasePlan, job.OutputPlanApply, "tfplan")}, "tfplan"},
		{
			"one path twice",
			[]job.Step{
				declares(
					job.PhasePlan,
					job.OutputPlanApply,
					"tfplan",
				),
				declares(job.PhasePlan, job.OutputPlanApply, "tfplan"),
			},
			"tfplan",
		},
		{"two paths", []job.Step{
			declares(job.PhasePlan, job.OutputPlanApply, "a"), declares(job.PhasePlan, job.OutputPlanApply, "b"),
		}, ""},
		{"another kind", []job.Step{declares(job.PhasePlan, job.OutputPlanDisplay, "a")}, ""},
		{"a step of the apply phase", []job.Step{declares(job.PhaseApply, job.OutputPlanApply, "a")}, ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			j := jobWithPhases(validStoredPlan(), job.PhasePlan, job.PhaseApply)
			j.Spec.Steps = tc.steps

			got, err := assignmentPlan(j, 1)
			if err != nil || got.Parts[1].Kind != string(job.OutputPlanApply) || got.Parts[1].Path != tc.want {
				t.Fatalf("plan = %+v, %v; want the path %q", got, err, tc.want)
			}
		})
	}
}
