package job_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
)

// badIntents returns the intents that each layer refuses.
func badIntents() map[string]job.DeliveryIntent {
	return map[string]job.DeliveryIntent{
		"no branch":           {Branch: "", Changes: "sha256:1"},
		"no digest":           {Branch: "dustpan/job-1", Changes: ""},
		"a control character": {Branch: "dustpan/job-1\nx", Changes: "sha256:1"},
	}
}

// TestRecorderChecksTheBeginOfACommit gives the recorder a store that takes
// everything, so that each refusal is the one of the recorder.
func TestRecorderChecksTheBeginOfACommit(t *testing.T) {
	t.Parallel()

	good := job.DeliveryIntent{Branch: "dustpan/job-1", Changes: "sha256:1"}

	for name, in := range badIntents() {
		rig := newGateRig(t, "opentofu", job.PhaseDeliver, nil)
		if err := rig.recorder.BeginCommit(t.Context(), rig.claim, in); !errors.Is(err, job.ErrInvalid) ||
			rig.store.count() != 0 {
			t.Errorf("%s: BeginCommit = %v with %d writes, want ErrInvalid and none", name, err, rig.store.count())
		}
	}

	for kind, writes := range map[job.PhaseKind]int{job.PhaseDeliver: 1, job.PhasePlan: 0, job.PhaseApply: 0} {
		rig := newGateRig(t, "opentofu", kind, nil)

		err := rig.recorder.BeginCommit(t.Context(), rig.claim, good)
		if errors.Is(err, job.ErrInvalid) != (writes == 0) || rig.store.count() != writes {
			t.Errorf("BeginCommit in the phase %s = %v with %d writes, want %d", kind, err, rig.store.count(), writes)
		}
	}
}

// TestTheRecordRulesCheckTheirInput calls the rules that a store runs in its
// transaction, without the service in front of them.
func TestTheRecordRulesCheckTheirInput(t *testing.T) {
	t.Parallel()

	newJob := func(kind job.PhaseKind, s job.State) *job.Job {
		var (
			j job.Job
			p job.Phase
		)

		p.Kind, p.Claims = kind, 1
		j.State, j.Phases = s, []job.Phase{p}
		j.Spec.Executor, j.Spec.Delivery = job.ExecutorWriteBack, job.DeliveryReviewRequest

		return &j
	}

	var key job.StepKey

	good := job.DeliveryIntent{Branch: "dustpan/job-1", Changes: "sha256:1"}

	for name, in := range badIntents() {
		j := newJob(job.PhaseDeliver, job.StateRunning)
		if _, err := job.BeginCommitRecord(j, key, in, time.UnixMilli(1)); !errors.Is(err, job.ErrInvalid) ||
			j.Intent != nil {
			t.Errorf("%s: BeginCommitRecord = %v, want ErrInvalid", name, err)
		}
	}

	if _, err := job.BeginCommitRecord(
		newJob(job.PhasePlan, job.StateRunning),
		key,
		good,
		time.UnixMilli(1),
	); !errors.Is(
		err,
		job.ErrInvalid,
	) {
		t.Errorf("BeginCommitRecord in a plan phase = %v, want ErrInvalid", err)
	}

	for name, c := range map[string]job.Cleanup{
		"no state":              {State: "", Reason: "", At: time.Time{}},
		"kept with no reason":   {State: job.CleanupKept, Reason: "", At: time.Time{}},
		"deleted with a reason": {State: job.CleanupDeleted, Reason: "x", At: time.Time{}},
		"a reason with a line":  {State: job.CleanupKept, Reason: "a\nb", At: time.Time{}},
		"closing with a reason": {State: job.CleanupClosing, Reason: "x", At: time.Time{}},
	} {
		j := newJob(job.PhaseDeliver, job.StateFailed)
		j.Intent = &good

		if _, err := job.SetCleanupRecord(
			j,
			c,
			time.UnixMilli(1),
		); !errors.Is(err, job.ErrInvalid) ||
			j.Cleanup != nil {
			t.Errorf("%s: SetCleanupRecord = %v, want ErrInvalid", name, err)
		}
	}
}
