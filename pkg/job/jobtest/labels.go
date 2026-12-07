package jobtest

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
)

// The labels of the cases of the required labels.
const (
	labelRegion = "region"
	labelGPU    = "gpu"
	labelA100   = "a100"
	regionEU    = "eu-west"
	gpuYes      = "yes"
)

// labelsCases returns the cases of the required labels of a job.
func labelsCases() []suiteCase {
	return []suiteCase{
		{"claim: a job with required labels goes only to a runner that holds each label", testRequiredLabelsSubset},
	}
}

// testRequiredLabelsSubset proves that the claim matches the required labels
// of a job as a subset of the labels of the runner, in the claim of the
// store. A runner that misses one label, or holds one with another value,
// gets no work, and the job stays as it was. A runner that holds each label,
// and more, gets the job.
//
// Defense in depth: the job spec refuses labels that are not valid, and the
// runner protocol takes the labels of the runner from the stored runner. This
// case sends each claim directly to the claimer, as if those layers failed.
func testRequiredLabelsSubset(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := newJob(f.unit, job.OperationPlan, "")

	spec, err := j.Spec.WithRequiredLabels(map[string]string{labelRegion: regionEU, labelGPU: gpuYes})
	if err != nil {
		t.Fatalf("WithRequiredLabels = %v", err)
	}

	j.Spec = spec
	stored := create(t, h, f, j, dispatchOf(j))

	for name, labels := range map[string]map[string]string{
		"a runner with no labels":                    nil,
		"a runner that misses one label":             {labelRegion: regionEU},
		"a runner with another value of one label":   {labelRegion: "us-east", labelGPU: gpuYes},
		"a runner whose label differs in case":       {labelRegion: "EU-WEST", labelGPU: gpuYes},
		"a runner whose label key differs in case":   {"Region": regionEU, labelGPU: gpuYes},
		"a runner with one label and another key":    {labelRegion: regionEU, "gpus": gpuYes},
		"a runner with the labels of another layout": {labelRegion + "=" + regionEU: "", labelGPU: gpuYes},
	} {
		noLabelWork(t, h, &stored, name, labels)
	}

	req := request(runnerTwo, time.Minute, runnerKind(&stored))
	req.Labels = map[string]string{labelRegion: regionEU, labelGPU: gpuYes, "zone": "b"}

	a, err := h.Claimer.Claim(t.Context(), req)
	if err != nil {
		t.Fatalf("Claim by a runner that holds each label and one more = %v", err)
	}

	if a.Job.ID != stored.ID || a.Claim.Claim.Owner != runnerTwo {
		t.Fatalf("assignment = job %s for %q, want job %s for %q", a.Job.ID, a.Claim.Claim.Owner, stored.ID, runnerTwo)
	}

	if got := a.Job.Spec.RequiredLabels(); len(got) != 2 || got[labelRegion] != regionEU || got[labelGPU] != gpuYes {
		t.Fatalf("required labels of the claimed job = %v, want region=eu-west and gpu=yes", got)
	}
}

// noLabelWork fails t unless a claim with labels finds no work, and the job
// stored and the operation of its phase stay as they were.
func noLabelWork(t *testing.T, h Harness, stored *job.Job, name string, labels map[string]string) {
	t.Helper()

	req := request(runnerOne, time.Minute, runnerKind(stored))
	req.Labels = labels

	_, err := h.Claimer.Claim(t.Context(), req)
	if !errors.Is(err, durable.ErrNoWork) {
		t.Fatalf("Claim by %s = %v, want durable.ErrNoWork", name, err)
	}

	got := jobOf(t, h, stored.ID)
	if got.State != stored.State || got.Version != stored.Version || got.Phases[0].Claims != 0 {
		t.Fatalf("job after the claim by %s = %s at version %d with %d claims; want %s at version %d, no claim",
			name, got.State, got.Version, got.Phases[0].Claims, stored.State, stored.Version)
	}

	if op := opOfPhase(t, h, &got); op.State != durable.StatePending {
		t.Fatalf("operation after the claim by %s = %s, want pending", name, op.State)
	}
}

// opOfPhase returns the durable operation of the current phase of j.
func opOfPhase(t *testing.T, h Harness, j *job.Job) durable.Operation {
	t.Helper()

	op, err := h.Durable.Get(t.Context(), durable.ID(j.Phases[j.Current].Operation))
	if err != nil {
		t.Fatalf("durable Get of the operation of job %s = %v", j.ID, err)
	}

	return op
}
