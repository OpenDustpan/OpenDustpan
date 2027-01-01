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
		{"valid", job.RestoreMark{Restore: "rst-1", At: at, State: job.StateRunning, Live: nil}, true},
		{"no restore ID", job.RestoreMark{Restore: "", At: at, State: job.StateQueued, Live: nil}, true},
		{"no time", job.RestoreMark{Restore: "rst-1", At: time.Time{}, State: job.StateRunning, Live: nil}, false},
		{"an ended state", job.RestoreMark{Restore: "rst-1", At: at, State: job.StateFailed, Live: nil}, false},
		{"an unknown state", job.RestoreMark{Restore: "rst-1", At: at, State: "paused", Live: nil}, false},
		{"no state", job.RestoreMark{Restore: "rst-1", At: at, State: "", Live: nil}, false},
		{"a line break", job.RestoreMark{Restore: "rst-1\nx", At: at, State: job.StateRunning, Live: nil}, false},
		{"a space", job.RestoreMark{Restore: "rst 1", At: at, State: job.StateRunning, Live: nil}, false},
		{"not ASCII", job.RestoreMark{Restore: "rst-\u00e9", At: at, State: job.StateRunning, Live: nil}, false},
		{
			"too long",
			job.RestoreMark{Restore: strings.Repeat("a", 129), At: at, State: job.StateRunning, Live: nil},
			false,
		},
		{"a live step", withLive(at, job.StateRunning, "apply"), true},
		{"a live phase", withLive(at, job.StateCanceling, ""), true},
		{"a live record that did not decode", withLive(at, "", ""), true},
		{"a live step with no state", withLive(at, "", "apply"), false},
		{"an ended live state", withLive(at, job.StateSucceeded, "apply"), false},
		{"an unknown live state", withLive(at, "paused", ""), false},
		{"a live commit", withBranch(at, job.WriteBackStepCommit, "fix/net"), true},
		{"a live branch with no commit", withBranch(at, "apply", "fix/net"), false},
		{"a live branch with a line break", withBranch(at, job.WriteBackStepCommit, "fix\nnet"), false},
		{"a live branch that is too long", withBranch(at, job.WriteBackStepCommit, strings.Repeat("b", 256)), false},
		{"a live step with a line break", withLive(at, job.StateRunning, "apply\nx"), false},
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

// withLive returns a valid mark with the live state and the live step.
func withLive(at time.Time, state job.State, step string) job.RestoreMark {
	return job.RestoreMark{
		Restore: "rst-1", At: at, State: job.StateQueued, Live: &job.LiveJob{State: state, Step: step, Branch: ""},
	}
}

// withBranch returns a mark with the live step and the live branch.
func withBranch(at time.Time, step, branch string) job.RestoreMark {
	m := withLive(at, job.StateDispatched, step)
	m.Live.Branch = branch

	return m
}

// TestChangesNow proves which jobs change something now. A phase that does not
// exist counts as a change of a job that runs.
func TestChangesNow(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		state   job.State
		kind    job.PhaseKind
		current int
		want    bool
	}{
		{"a running apply", job.StateRunning, job.PhaseApply, 0, true},
		{"an apply that a person cancels", job.StateCanceling, job.PhaseApply, 0, true},
		{"a running deliver phase", job.StateRunning, job.PhaseDeliver, 0, true},
		{"a running plan", job.StateRunning, job.PhasePlan, 0, false},
		{"a dispatched apply", job.StateDispatched, job.PhaseApply, 0, false},
		{"a running job after its last phase", job.StateRunning, job.PhasePlan, 1, true},
		{"a running job before its first phase", job.StateRunning, job.PhasePlan, -1, true},
		{"a queued job after its last phase", job.StateQueued, job.PhaseApply, 1, false},
	} {
		var (
			j job.Job
			p job.Phase
		)

		p.Kind = tc.kind
		j.State, j.Current, j.Phases = tc.state, tc.current, []job.Phase{p}

		if got := j.ChangesNow(); got != tc.want {
			t.Errorf("%s: ChangesNow() = %t, want %t", tc.name, got, tc.want)
		}
	}
}

// TestLiveChange proves which open jobs of the replaced data can have made a
// change with no known result.
func TestLiveChange(t *testing.T) {
	t.Parallel()

	const applyStep = "apply"

	step := func(name string) []job.StepRecord {
		var r job.StepRecord

		r.Name = name

		return []job.StepRecord{r}
	}

	for _, tc := range []struct {
		name   string
		state  job.State
		kind   job.PhaseKind
		steps  []job.StepRecord
		intent *job.DeliveryIntent
		want   *job.LiveJob
	}{
		{"a begun change", job.StateRunning, job.PhaseApply, step(applyStep), nil, &job.LiveJob{State: job.StateRunning, Step: applyStep, Branch: ""}},
		{"a begun change that a person cancels", job.StateCanceling, job.PhaseApply, step(applyStep), nil, &job.LiveJob{State: job.StateCanceling, Step: applyStep, Branch: ""}},
		{"a claimed phase with no begun change", job.StateRunning, job.PhaseApply, step("init"), nil, &job.LiveJob{State: job.StateRunning, Step: "", Branch: ""}},
		{"a begun commit", job.StateRunning, job.PhaseDeliver, nil, &job.DeliveryIntent{Branch: "b", Changes: "c"}, &job.LiveJob{State: job.StateRunning, Step: job.WriteBackStepCommit, Branch: "b"}},
		{"a begun commit that waits again", job.StateDispatched, job.PhaseDeliver, nil, &job.DeliveryIntent{Branch: "b", Changes: "c"}, &job.LiveJob{State: job.StateDispatched, Step: job.WriteBackStepCommit, Branch: "b"}},
		{"a delivery that waits for its state", job.StateAwaitingState, job.PhaseDeliver, nil, &job.DeliveryIntent{Branch: "b", Changes: "c"}, &job.LiveJob{State: job.StateAwaitingState, Step: job.WriteBackStepCommit, Branch: "b"}},
		{"a claimed plan", job.StateRunning, job.PhasePlan, step("init"), nil, nil},
		{"a queued apply after a release", job.StateQueued, job.PhaseApply, nil, nil, nil},
		{"an ended apply", job.StateSucceeded, job.PhaseApply, step(applyStep), nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var (
				j             job.Job
				p             job.Phase
				initial, edit job.Step
			)

			initial.Name, edit.Name, edit.ChangesResources = "init", applyStep, true
			p.Kind, p.Steps = tc.kind, tc.steps
			j.State, j.Intent, j.Phases = tc.state, tc.intent, []job.Phase{p}
			j.Spec.Steps = []job.Step{initial, edit}

			got := job.LiveChange(&j)
			if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
				t.Fatalf("LiveChange() = %+v, want %+v", got, tc.want)
			}

			j.Current = len(j.Phases)
			if got = job.LiveChange(&j); (got != nil) != (tc.want != nil || tc.state == job.StateRunning) {
				t.Fatalf("LiveChange() of a phase that does not exist = %+v, want a change of a running job", got)
			}

			if tc.want != nil && tc.want.Step == "" && got.State != "" {
				t.Fatalf("LiveChange() of a phase that does not exist = %+v, want a state that is not known", got)
			}
		})
	}
}

// TestLiveJobChangeBegan proves when a restore must take a live change into
// account: after the begin of a step, and for a record that nobody can read.
func TestLiveJobChangeBegan(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		live *job.LiveJob
		want bool
	}{
		{"none", nil, false},
		{"a phase with no begun step", &job.LiveJob{State: job.StateRunning, Step: "", Branch: ""}, false},
		{"a begun step", &job.LiveJob{State: job.StateRunning, Step: "apply", Branch: ""}, true},
		{"a record that did not decode", &job.LiveJob{State: "", Step: "", Branch: ""}, true},
	} {
		if got := tc.live.ChangeBegan(); got != tc.want {
			t.Errorf("%s: ChangeBegan() = %t, want %t", tc.name, got, tc.want)
		}
	}
}

// TestAfterRestoreOfALiveChange proves that a job whose change ran only in the
// replaced data ends failed, with a reason that says so, and that the reason of
// the backup comes first.
func TestAfterRestoreOfALiveChange(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		executor job.ExecutorKind
		live     job.LiveJob
		want     []string
	}{
		{"a step", job.ExecutorRunner, job.LiveJob{State: job.StateRunning, Step: "apply", Branch: ""}, []string{`"apply"`, "the result is not known", "the resources"}},
		{"the longest step", job.ExecutorRunner, job.LiveJob{State: job.StateRunning, Step: strings.Repeat("a", job.MaxStepName), Branch: ""}, []string{"the result is not known"}},
		{"a phase", job.ExecutorRunner, job.LiveJob{State: job.StateRunning, Step: "", Branch: ""}, []string{"in a phase that changes resources", "no begin of a change"}},
		{"a commit", job.ExecutorWriteBack, job.LiveJob{State: job.StateDispatched, Step: job.WriteBackStepCommit, Branch: "fix/net"}, []string{`"fix/net"`, "the result is not known", `"` + job.TrailerJob + `: job-1"`}},
		{"the longest branch", job.ExecutorWriteBack, job.LiveJob{State: job.StateRunning, Step: job.WriteBackStepCommit, Branch: strings.Repeat("b", 255)}, []string{"its commit", "the result is not known", `"` + job.TrailerJob + `: job-1"`}},
		{"a branch that a quote makes longer", job.ExecutorWriteBack, job.LiveJob{State: job.StateRunning, Step: job.WriteBackStepCommit, Branch: strings.Repeat(`"`, 255)}, []string{"its commit", "restored.live names the branch", `"` + job.TrailerJob + `: job-1"`}},
		{"a record that did not decode", job.ExecutorRunner, job.LiveJob{State: "", Step: "", Branch: ""}, []string{"does not decode", "it is not known if a change ran"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			for _, state := range []job.State{job.StateQueued, job.StateRunning, job.StateCanceling} {
				var j job.Job

				j.ID, j.State, j.Spec.Executor, j.Spec.Operation = "job-1", state, tc.executor, job.OperationApply
				checkLiveEnd(t, &j, &tc.live, tc.want)
			}
		})
	}
}

// checkLiveEnd checks that j, whose change ran only in the replaced data, ends
// failed with each text of want, and that the reason of a commit in the backup
// comes first.
func checkLiveEnd(t *testing.T, j *job.Job, live *job.LiveJob, want []string) {
	t.Helper()

	got, reason := j.AfterRestore(live)
	if got != job.StateFailed {
		t.Errorf("%s: state %s, want failed", j.State, got)
	}

	for _, text := range want {
		if !strings.Contains(reason, text) {
			t.Errorf("%s: reason %q, want %q in it", j.State, reason, text)
		}
	}

	if err := audit.ValidateReason(reason); err != nil {
		t.Errorf("reason: %v", err)
	}

	j.Intent = &job.DeliveryIntent{Branch: strings.Repeat(`"`, 255), Changes: "abc"}

	_, reason = j.AfterRestore(live)
	if err := audit.ValidateReason(reason); err != nil ||
		!strings.Contains(reason, "its commit: the result is not known") {
		t.Errorf("%s: reason %q, %v; want a short one with the commit of the backup", j.State, reason, err)
	}

	j.Intent.Branch = "opendustpan/net"

	_, reason = j.AfterRestore(live)
	if !strings.Contains(reason, `"opendustpan/net"`) {
		t.Errorf("%s: reason %q, want the reason of the backup", j.State, reason)
	}
}

// TestLostClaimNamesTheRestore proves that only a job that a restore ended
// gives ErrRestored. A job with the mark that ended later does not.
func TestLostClaimNamesTheRestore(t *testing.T) {
	t.Parallel()

	mark := &job.RestoreMark{Restore: "rst-1", At: time.UnixMilli(1), State: job.StateRunning, Live: nil}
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

		if _, reason := j.AfterRestore(nil); reason != job.ReasonRestored {
			t.Errorf("%s with no commit: reason %q, want %q", state, reason, job.ReasonRestored)
		}

		j.ID = "job-1"
		j.Intent = &job.DeliveryIntent{Branch: "opendustpan/net", Changes: "abc"}

		for delivery, next := range map[job.Delivery]string{
			job.DeliveryReviewRequest: "The server closes the review request",
			job.DeliveryDirectPush:    `Search the branch for the trailer "` + job.TrailerJob + `: job-1"`,
		} {
			j.Spec.Delivery = delivery

			got, reason := j.AfterRestore(nil)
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

		if got, reason := j.AfterRestore(nil); got != tc.want {
			t.Errorf("%s: AfterRestore(nil) = %s (%s), want %s", tc.name, got, reason, tc.want)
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
