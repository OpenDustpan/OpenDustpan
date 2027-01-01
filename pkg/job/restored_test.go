package job_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
)

// TestRestoreMarkValidate proves that a mark that no restore writes is not
// valid.
func TestRestoreMarkValidate(t *testing.T) {
	t.Parallel()

	at := time.UnixMilli(1)

	cases := []struct {
		name string
		mark job.RestoreMark
		ok   bool
	}{
		{"valid", job.RestoreMark{Restore: "rst-1", At: at, State: job.StateRunning}, true},
		{"no restore ID", job.RestoreMark{Restore: "", At: at, State: job.StateQueued}, true},
		{"no time", job.RestoreMark{Restore: "rst-1", At: time.Time{}, State: job.StateRunning}, false},
		{"an ended state", job.RestoreMark{Restore: "rst-1", At: at, State: job.StateFailed}, false},
		{"an unknown state", job.RestoreMark{Restore: "rst-1", At: at, State: "paused"}, false},
		{"no state", job.RestoreMark{Restore: "rst-1", At: at, State: ""}, false},
		{"a line break", job.RestoreMark{Restore: "rst-1\nx", At: at, State: job.StateRunning}, false},
		{"a space", job.RestoreMark{Restore: "rst 1", At: at, State: job.StateRunning}, false},
		{"not ASCII", job.RestoreMark{Restore: "rst-\u00e9", At: at, State: job.StateRunning}, false},
		{"too long", job.RestoreMark{Restore: strings.Repeat("a", 129), At: at, State: job.StateRunning}, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := tc.mark.Validate()
			if tc.ok != (err == nil) || (err != nil && !errors.Is(err, job.ErrInvalid)) {
				t.Fatalf("Validate() = %v, want valid %v", err, tc.ok)
			}
		})
	}
}

// TestLostClaimNamesTheRestore proves that only a job that a restore ended
// gives ErrRestored. A job with the mark that ended later does not.
func TestLostClaimNamesTheRestore(t *testing.T) {
	t.Parallel()

	mark := &job.RestoreMark{Restore: "rst-1", At: time.UnixMilli(1), State: job.StateRunning}
	cases := []struct {
		name  string
		op    job.Operation
		state job.State
		mark  *job.RestoreMark
		want  bool
	}{
		{"an apply that the restore ended", job.OperationApply, job.StateFailed, mark, true},
		{"an apply with no mark", job.OperationApply, job.StateFailed, nil, false},
		{"a plan that ended after the restore", job.OperationPlan, job.StateFailed, mark, false},
		{"an open job with the mark", job.OperationPlan, job.StateRunning, mark, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var j job.Job

			j.ID, j.State, j.Restored = "job-1", tc.state, tc.mark
			j.Spec.Operation, j.Spec.Executor = tc.op, job.ExecutorRunner

			err := job.LostClaim(&j)
			if !errors.Is(err, job.ErrClaimLost) || !errors.Is(err, durable.ErrClaimLost) {
				t.Fatalf("LostClaim() = %v, want ErrClaimLost and durable.ErrClaimLost", err)
			}

			if got := errors.Is(err, job.ErrRestored); got != tc.want {
				t.Fatalf("LostClaim() names the restore = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestAfterRestoreOfAWriteBack proves that a write-back whose commit began ends
// failed with the branch in its reason, in each state, and that the reason
// passes as the reason of an audit entry.
func TestAfterRestoreOfAWriteBack(t *testing.T) {
	t.Parallel()

	for _, state := range []job.State{job.StateRunning, job.StateCanceling} {
		var j job.Job

		j.State, j.Spec.Executor, j.Spec.Operation = state, job.ExecutorWriteBack, job.OperationApply

		if _, reason := j.AfterRestore(); reason != job.ReasonRestored {
			t.Errorf("%s with no commit: reason %q, want %q", state, reason, job.ReasonRestored)
		}

		j.ID = "job-1"
		j.Intent = &job.DeliveryIntent{Branch: "opendustpan/net", Changes: "abc"}

		for delivery, next := range map[job.Delivery]string{
			job.DeliveryReviewRequest: "The server closes the review request",
			job.DeliveryDirectPush:    `Search the branch for the trailer "` + job.TrailerJob + `: job-1"`,
		} {
			j.Spec.Delivery = delivery

			got, reason := j.AfterRestore()
			if got != job.StateFailed || !strings.Contains(reason, `"opendustpan/net"`) ||
				!strings.Contains(reason, "the result is not known") || !strings.Contains(reason, next) {
				t.Errorf(
					"%s after the commit began: %s %q, want failed with the branch and %q",
					state,
					got,
					reason,
					next,
				)
			}

			if err := audit.ValidateReason(reason); err != nil {
				t.Errorf("reason: %v", err)
			}
		}
	}
}

// A job that waits for a runner did not start its apply, so a restore ends it
// canceled. A recorded step that the job does not have can have changed
// resources, so the job ends failed.
func TestAfterRestoreCountsAnUnknownStep(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		steps []job.StepRecord
		want  job.State
	}{
		{"no recorded step", nil, job.StateCanceled},
		{
			"an unknown step",
			[]job.StepRecord{{
				Name: "gone", Token: 0, ExitCode: 0, StartedAt: time.Time{}, FinishedAt: time.Time{},
				Log: nil, Earlier: nil, CleanupMode: "", RunAs: nil,
			}},
			job.StateFailed,
		},
	} {
		var j job.Job
		j.State = job.StateQueued

		var phase job.Phase
		phase.Kind = job.PhaseApply
		phase.Steps = tc.steps
		j.Phases = []job.Phase{phase}

		if got, reason := j.AfterRestore(); got != tc.want {
			t.Errorf("%s: AfterRestore() = %s (%s), want %s", tc.name, got, reason, tc.want)
		}
	}
}

func TestRestoreChangeStepSkipsDelivery(t *testing.T) {
	t.Parallel()

	var push, apply job.Phase
	push.Kind, apply.Kind = job.PhaseDeliver, job.PhaseApply
	push.Steps, apply.Steps = make([]job.StepRecord, 1), make([]job.StepRecord, 1)
	push.Steps[0].Name, apply.Steps[0].Name = "push", "change"

	var j job.Job
	j.Phases = []job.Phase{push}
	if name, began := j.RestoreChangeStep(); began || name != "" {
		t.Fatalf("delivery only: got %q, %t", name, began)
	}

	j.Phases = append(j.Phases, apply)
	if name, began := j.RestoreChangeStep(); !began || name != "change" {
		t.Fatalf("delivery then apply: got %q, %t", name, began)
	}
}
