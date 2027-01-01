package job_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

func TestDefaultPhases(t *testing.T) {
	t.Parallel()

	tests := []struct {
		executor job.ExecutorKind
		op       job.Operation
		want     []job.PhaseKind
		err      error
	}{
		{job.ExecutorRunner, job.OperationPlan, []job.PhaseKind{job.PhasePlan}, nil},
		{job.ExecutorRunner, job.OperationApply, []job.PhaseKind{job.PhasePlan, job.PhaseApply}, nil},
		{job.ExecutorRunner, job.OperationDestroy, []job.PhaseKind{job.PhasePlan, job.PhaseApply}, nil},
		{job.ExecutorRunner, job.OperationRefresh, []job.PhaseKind{job.PhaseApply}, nil},
		{job.ExecutorWriteBack, job.OperationApply, []job.PhaseKind{job.PhaseDeliver}, nil},
		{job.ExecutorWriteBack, job.OperationPlan, nil, job.ErrUnsupported},
		{job.ExecutorWriteBack, job.OperationDestroy, nil, job.ErrUnsupported},
		{job.ExecutorWriteBack, job.OperationRefresh, nil, job.ErrUnsupported},
		{job.ExecutorRunner, "import", nil, job.ErrInvalid},
		{"ci", job.OperationApply, nil, job.ErrInvalid},
	}

	for _, tt := range tests {
		t.Run(string(tt.executor)+"/"+string(tt.op), func(t *testing.T) {
			t.Parallel()

			got, err := job.DefaultPhases(tt.executor, tt.op)
			if !errors.Is(err, tt.err) {
				t.Fatalf("DefaultPhases() error = %v, want %v", err, tt.err)
			}

			if !slices.Equal(got, tt.want) {
				t.Fatalf("DefaultPhases() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPhaseKindChanges(t *testing.T) {
	t.Parallel()

	for kind, want := range map[job.PhaseKind]bool{job.PhasePlan: false, job.PhaseApply: true, job.PhaseDeliver: true} {
		if got := kind.Changes(); got != want {
			t.Errorf("%s.Changes() = %t, want %t", kind, got, want)
		}
	}
}

func TestFinishEvent(t *testing.T) {
	t.Parallel()

	ok := job.Outcome{LeaseLost: false, Succeeded: true, Message: "", ResourcesLeft: nil, UnstoredState: nil}
	failed := job.Outcome{
		LeaseLost:     false,
		Succeeded:     false,
		Message:       "exit code 1",
		ResourcesLeft: nil,
		UnstoredState: nil,
	}

	tests := []struct {
		name string
		kind job.PhaseKind
		last bool
		o    job.Outcome
		want job.Event
	}{
		{"plan with more phases", job.PhasePlan, false, ok, job.EventPhaseDone},
		{"last plan", job.PhasePlan, true, ok, job.EventLastPhaseDone},
		{"last apply", job.PhaseApply, true, ok, job.EventLastPhaseDone},
		{"deliver waits for state", job.PhaseDeliver, true, ok, job.EventDelivered},
		{"failed plan", job.PhasePlan, false, failed, job.EventPhaseFailed},
		{"failed apply", job.PhaseApply, true, failed, job.EventPhaseFailed},
		{"failed deliver", job.PhaseDeliver, true, failed, job.EventPhaseFailed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := job.FinishEvent(tt.kind, tt.last, tt.o); got != tt.want {
				t.Fatalf("FinishEvent() = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestAfterLostClaim(t *testing.T) {
	t.Parallel()

	steps := []job.Step{applyStep("init", false), applyStep("apply", true), applyStep("notify", false)}

	tests := []struct {
		name    string
		records []job.StepRecord
		ev      job.Event
		want    job.Event
	}{
		{"takeover, nothing started", nil, job.EventClaim, job.EventClaim},
		{"takeover, safe step started", []job.StepRecord{begun("init", 1)}, job.EventClaim, job.EventClaim},
		{
			"takeover, safe step done",
			[]job.StepRecord{ended("init", 1)},
			job.EventClaim, job.EventClaim,
		},
		{
			"takeover, change started",
			[]job.StepRecord{ended("init", 1), begun("apply", 1)},
			job.EventClaim, job.EventPhaseFailed,
		},
		{
			"takeover, change done",
			[]job.StepRecord{ended("init", 1), ended("apply", 1)},
			job.EventClaim, job.EventPhaseFailed,
		},
		{
			"takeover, change done under the first of two claims",
			[]job.StepRecord{ended("init", 1), ended("apply", 1), ended("init", 2)},
			job.EventClaim, job.EventPhaseFailed,
		},
		{"release, nothing started", nil, job.EventRelease, job.EventRelease},
		{"release, safe step done", []job.StepRecord{ended("init", 1)}, job.EventRelease, job.EventRelease},
		{
			"release, change started",
			[]job.StepRecord{ended("init", 1), begun("apply", 1)},
			job.EventRelease, job.EventPhaseFailed,
		},
		{
			"release after change, safe step started",
			[]job.StepRecord{ended("init", 1), ended("apply", 1), begun("notify", 1)},
			job.EventRelease, job.EventPhaseFailed,
		},
		{
			"a record of an unknown step does not count",
			[]job.StepRecord{begun("other", 1)},
			job.EventRelease, job.EventRelease,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, reason := job.AfterLostClaim(steps, tt.records, tt.ev)
			if got != tt.want {
				t.Fatalf("AfterLostClaim() = %s, want %s", got, tt.want)
			}

			if (got == job.EventPhaseFailed) != (reason != "") {
				t.Fatalf("AfterLostClaim() reason = %q for %s", reason, got)
			}

			checkLostClaimEvent(t, tt.ev, got)
		})
	}
}

// checkLostClaimEvent fails t when got, the event of AfterLostClaim for
// ev, is not allowed in the states where it applies, or when a failure
// does not end the job failed.
func checkLostClaimEvent(t *testing.T, ev, got job.Event) {
	t.Helper()

	// A takeover during a cancel never happens: the durable store ends a
	// canceled operation whose claim expired, and the reconcile schedule
	// applies AfterOperationEnded.
	from := []job.State{job.StateRunning}
	if ev == job.EventRelease {
		from = append(from, job.StateCanceling)
	}

	for _, s := range from {
		to, err := job.Next(s, got)
		if err != nil {
			t.Fatalf("Next(%s, %s) = %v", s, got, err)
		}

		if got == job.EventPhaseFailed && to != job.StateFailed {
			t.Fatalf("Next(%s, %s) = %s, want failed", s, got, to)
		}
	}
}

// lostPush returns a direct push in state whose commit began.
func lostPush(state job.State) job.Job {
	j := jobIn(state, nil)
	j.ID = "job-1"
	j.Spec = newSpec(identity.NamespaceObject("acme"), job.OperationApply, job.ExecutorWriteBack)
	j.Spec.Delivery = job.DeliveryDirectPush
	j.Phases = []job.Phase{phaseOf(job.PhaseDeliver, 1, nil)}
	j.Intent = &job.DeliveryIntent{Branch: "main", Changes: "sha256:c0ffee"}

	return j
}

// TestAfterOperationEndedDuringAPush gives a direct push whose operation ended.
// The reason names the trailer one time, and only after the push began.
func TestAfterOperationEndedDuringAPush(t *testing.T) {
	t.Parallel()

	for _, missing := range []bool{false, true} {
		for _, state := range []job.State{job.StateCanceling, job.StateDispatched, job.StateRunning} {
			j := lostPush(state)

			ev, reason, err := job.AfterOperationEnded(&job.Orphan{Job: j, Missing: missing})
			if err != nil || ev != job.EventPhaseFailed || strings.Count(reason, `"Dustpan-Job: job-1"`) != 1 {
				t.Errorf("%s after the push began: %s, %q, %v", state, ev, reason, err)
			}

			if state == job.StateCanceling && !strings.Contains(reason, "It is not known") {
				t.Errorf("%s: reason = %q, want that the result is not known", state, reason)
			}

			j.Intent = nil

			_, reason, err = job.AfterOperationEnded(&job.Orphan{Job: j, Missing: missing})
			if err != nil || strings.Contains(reason, "Dustpan-Job") {
				t.Errorf("%s before the push: reason = %q, %v", state, reason, err)
			}
		}
	}
}

// TestJobNextOfACancel cancels jobs with and without the record of a change. Only a
// dispatched job with such a record ends failed: a running one waits for its executor.
func TestJobNextOfACancel(t *testing.T) {
	t.Parallel()

	runner := func(state job.State, plan ...job.StepRecord) job.Job {
		j := jobIn(state, nil)
		j.Spec = newSpec(identity.NamespaceObject("acme"), job.OperationApply, job.ExecutorRunner)
		j.Spec.Steps = []job.Step{applyStep("init", false), applyStep("apply", true)}
		j.Phases = []job.Phase{phaseOf(job.PhasePlan, 1, plan), phaseOf(job.PhaseApply, 0, nil)}
		j.Current = 1

		return j
	}

	for _, tc := range []struct {
		name string
		job  job.Job
		want job.State
	}{
		{"a push that waits", lostPush(job.StateDispatched), job.StateFailed},
		{"a push that runs", lostPush(job.StateRunning), job.StateCanceling},
		{"an apply after its plan", runner(job.StateDispatched, ended("init", 1)), job.StateCanceled},
		{"an apply with no record", runner(job.StateDispatched), job.StateCanceled},
		{"a step that the job does not have", runner(job.StateDispatched, ended("other", 1)), job.StateFailed},
	} {
		if got, err := tc.job.Next(job.EventCancel); err != nil || got != tc.want {
			t.Errorf("%s: state after the cancel = %s, %v; want %s", tc.name, got, err, tc.want)
		}
	}

	expired := lostPush(job.StateDispatched)
	if got, err := expired.Next(job.EventExpire); err != nil || got != job.StateExpired {
		t.Errorf("state after the expiry = %s, %v; want %s", got, err, job.StateExpired)
	}

	done := lostPush(job.StateFailed)
	if _, err := done.Next(job.EventCancel); !errors.Is(err, job.ErrFinished) {
		t.Errorf("cancel of an ended job = %v, want ErrFinished", err)
	}
}

// TestAfterOperationEndedAfterADelivery gives a canceling direct push that recorded its
// delivery. The job waits for the state version, with no reason.
func TestAfterOperationEndedAfterADelivery(t *testing.T) {
	t.Parallel()

	for _, missing := range []bool{false, true} {
		j := lostPush(job.StateCanceling)
		j.Delivery = &job.DeliveryResult{
			Delivery: job.DeliveryDirectPush, Commit: "abc123", Branch: "main", ReviewRequest: "",
			MergedAt: time.Time{}, DeliveredAt: time.Time{},
		}

		ev, reason, err := job.AfterOperationEnded(&job.Orphan{Job: j, Missing: missing})
		if err != nil || ev != job.EventDelivered || reason != "" {
			t.Errorf("after the delivery: %s, %q, %v; want %s with no reason", ev, reason, err, job.EventDelivered)
		}
	}
}

// lostCase is a job whose operation ended with no Finish, and the end that it gets.
type lostCase struct {
	name    string
	state   job.State
	records []job.StepRecord
	missing bool
	want    job.Event
	end     job.State
	reason  string
}

// lostCases returns the cases of TestAfterOperationEnded.
func lostCases() []lostCase {
	changeBegun := []job.StepRecord{ended("init", 1), begun("apply", 1)}
	changeDone := []job.StepRecord{ended("init", 1), ended("apply", 1)}
	unknown := []job.StepRecord{begun("other", 1)}

	return []lostCase{
		{"dispatched, ended", job.StateDispatched, nil, false, job.EventPhaseFailed, job.StateFailed, ""},
		{
			"dispatched, restored", job.StateDispatched, nil, true, job.EventPhaseFailed, job.StateFailed,
			job.ReasonRestored,
		},
		{"running, no change", job.StateRunning, nil, false, job.EventPhaseFailed, job.StateFailed, ""},
		{"running, change began", job.StateRunning, changeBegun, false, job.EventPhaseFailed, job.StateFailed, ""},
		{"canceling, no change", job.StateCanceling, nil, false, job.EventRelease, job.StateCanceled, ""},
		{
			"canceling, safe step done", job.StateCanceling,
			[]job.StepRecord{ended("init", 1)},
			false,
			job.EventRelease, job.StateCanceled, "",
		},
		{
			"canceling, change began", job.StateCanceling, changeBegun, false, job.EventPhaseFailed,
			job.StateFailed, "",
		},
		{
			"canceling, change done", job.StateCanceling, changeDone, false, job.EventPhaseFailed,
			job.StateFailed, "",
		},
		{
			"canceling, restored, no change", job.StateCanceling, nil, true, job.EventRelease,
			job.StateCanceled, job.ReasonRestored,
		},
		{"canceling, unknown step", job.StateCanceling, unknown, false, job.EventPhaseFailed, job.StateFailed, ""},
		{
			"canceling, restored, unknown step",
			job.StateCanceling,
			unknown,
			true,
			job.EventPhaseFailed,
			job.StateFailed,
			"",
		},
	}
}

func TestAfterOperationEnded(t *testing.T) {
	t.Parallel()

	for _, tt := range lostCases() {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			j := jobIn(tt.state, nil)
			j.Spec = newSpec(identity.NamespaceObject("acme"), job.OperationRefresh, job.ExecutorRunner)
			j.Spec.Steps = []job.Step{applyStep("init", false), applyStep("apply", true)}
			j.Phases = []job.Phase{phaseOf(job.PhaseApply, 1, tt.records)}

			got, reason, err := job.AfterOperationEnded(&job.Orphan{Job: j, Missing: tt.missing})
			if err != nil || got != tt.want || reason == "" {
				t.Fatalf("AfterOperationEnded() = %s, %q, %v; want %s with a reason", got, reason, err, tt.want)
			}

			if tt.reason != "" && reason != tt.reason {
				t.Fatalf("AfterOperationEnded() reason = %q, want %q", reason, tt.reason)
			}

			if to, err := job.Next(tt.state, got); err != nil || to != tt.end {
				t.Fatalf("Next(%s, %s) = %s, %v; want %s", tt.state, got, to, err, tt.end)
			}
		})
	}

	queued := job.Orphan{Job: jobIn(job.StateQueued, nil), Missing: false}
	if _, _, err := job.AfterOperationEnded(&queued); !errors.Is(err, job.ErrTransition) {
		t.Fatalf("AfterOperationEnded(queued) = %v, want ErrTransition", err)
	}
}

func TestNeedsCommitLookup(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		claims int
		waits  int
		steps  []job.StepRecord
		want   bool
	}{
		{"first claim, nothing recorded", 1, 0, nil, false},
		{"first claim, commit began", 1, 0, []job.StepRecord{begun(job.WriteBackStepCommit, 1)}, true},
		{"takeover, nothing recorded", 2, 0, nil, true},
		{"takeover, commit ended", 2, 0, []job.StepRecord{ended(job.WriteBackStepCommit, 1)}, true},
		{"a claim after a wait, nothing recorded", 2, 1, nil, false},
		{"a claim after a wait, commit began", 2, 1, []job.StepRecord{begun(job.WriteBackStepCommit, 1)}, true},
		{"a takeover and a wait", 3, 1, nil, true},
		{"third claim", 3, 0, nil, true},
		{"first claim, other step", 1, 0, []job.StepRecord{begun(job.WriteBackStepReview, 1)}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			p := phaseOf(job.PhaseDeliver, tt.claims, tt.steps)
			p.Waits = tt.waits

			if got := job.NeedsCommitLookup(&p); got != tt.want {
				t.Fatalf("NeedsCommitLookup() = %t, want %t", got, tt.want)
			}
		})
	}
}

// phaseOf returns a phase of kind k with the count of claims and the step
// records steps.
func phaseOf(k job.PhaseKind, claims int, steps []job.StepRecord) job.Phase {
	return job.Phase{
		Kind:         k,
		Operation:    "op-1",
		Claims:       claims,
		Executor:     "runner-1",
		Steps:        steps,
		ProxyLogs:    nil,
		StateVersion: "",
		Plan:         nil,
		Gates:        nil,
		Approvals:    nil,
		StartedAt:    time.Time{},
		FinishedAt:   time.Time{},
		Refusals:     nil,
		Waits:        0,
		HeldToken:    0,
		Decision:     nil,
		Earlier:      nil,
		ReportedAt:   time.Time{},
	}
}

// begun returns the record of the step name that began under the claim
// token and did not end.
func begun(name string, token int64) job.StepRecord {
	return job.StepRecord{
		Name: name, Token: token, ExitCode: 0, StartedAt: time.Unix(10, 0), FinishedAt: time.Time{}, Log: nil,
		Earlier:     nil,
		CleanupMode: "",
		RunAs:       nil,
	}
}

// ended returns the record of the step name that began and ended under the
// claim token.
func ended(name string, token int64) job.StepRecord {
	r := begun(name, token)
	r.FinishedAt = time.Unix(20, 0)

	return r
}

func TestCheckCancel(t *testing.T) {
	t.Parallel()

	merged := time.Unix(100, 0)

	tests := []struct {
		name  string
		state job.State
		d     *job.DeliveryResult
		want  error
	}{
		{"queued", job.StateQueued, nil, nil},
		{"running", job.StateRunning, nil, nil},
		{"ended", job.StateSucceeded, nil, job.ErrFinished},
		{"review request open", job.StateAwaitingState, delivery(job.DeliveryReviewRequest, time.Time{}), nil},
		{
			"review request merged",
			job.StateAwaitingState, delivery(job.DeliveryReviewRequest, merged), job.ErrDelivered,
		},
		{"direct push", job.StateAwaitingState, delivery(job.DeliveryDirectPush, time.Time{}), job.ErrDelivered},
		{
			"direct push during a cancel",
			job.StateCanceling, delivery(job.DeliveryDirectPush, time.Time{}), job.ErrDelivered,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			j := jobIn(tt.state, tt.d)

			err := job.CheckCancel(&j)
			if (tt.want == nil && err != nil) || (tt.want != nil && !errors.Is(err, tt.want)) {
				t.Fatalf("CheckCancel() = %v, want %v", err, tt.want)
			}
		})
	}
}

// jobIn returns a job in state s with the delivery d.
func jobIn(s job.State, d *job.DeliveryResult) job.Job {
	return job.Job{
		ID:          "job-a",
		NamespaceID: "",
		Spec:        newSpec(identity.NamespaceObject("acme"), job.OperationApply, job.ExecutorWriteBack),
		State:       s,
		Wait:        job.WaitNone, WaitsFor: "",
		Reason:           "",
		Phases:           nil,
		Current:          0,
		StartedBy:        "al",
		Source:           job.SourceAPI,
		Agent:            "",
		AgentMode:        "",
		BreakGlass:       nil,
		Trigger:          nil,
		Delivery:         d,
		Closed:           nil,
		Intent:           nil,
		Cleanup:          nil,
		Verification:     job.VerificationNone,
		VerificationNote: nil,
		IdempotencyKey:   "",
		RequestHash:      "",
		Version:          1,
		CreatedAt:        time.Time{},
		UpdatedAt:        time.Time{},
		StateChangedAt:   time.Time{},
		StartedByID:      "",
		StartedWith:      "",
		Restored:         nil,
	}
}

// delivery returns a delivery result of d, merged at merged.
func delivery(d job.Delivery, merged time.Time) *job.DeliveryResult {
	return &job.DeliveryResult{
		Delivery: d, Commit: "def456", Branch: "main", ReviewRequest: "", MergedAt: merged,
		DeliveredAt: time.Unix(50, 0),
	}
}

func TestKeys(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, got, want string
	}{
		{"phase 0", job.PhaseKey("job-a", 0), "job-a/0"},
		{"phase 1", job.PhaseKey("job-a", 1), "job-a/1"},
		{"abandon", job.AbandonKey("job-a", time.UnixMilli(7)), "job-a/job.abandon/7"},
		{"runner kind", string(job.RunnerKind("rpl-1")), "job.runner.rpl-1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if tt.got != tt.want {
				t.Fatalf("got %q, want %q", tt.got, tt.want)
			}
		})
	}
}

// applyStep returns a step of the apply phase.
func applyStep(name string, changes bool) job.Step {
	return job.Step{
		Name: name, Role: job.RoleTool, Phase: job.PhaseApply, Args: []string{"tofu", name}, Env: nil, Dir: "",
		Timeout: 0, AllowFailure: false, ChangesResources: changes, Outputs: nil,
	}
}

// TestPassedApply proves which jobs passed the apply decision: the current
// phase is the apply phase or a phase after it. A job with no apply phase, or
// with a current phase out of range, never passed.
func TestPassedApply(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		kinds   []job.PhaseKind
		current int
		want    bool
	}{
		{"plan before apply", []job.PhaseKind{job.PhasePlan, job.PhaseApply}, 0, false},
		{"apply after plan", []job.PhaseKind{job.PhasePlan, job.PhaseApply}, 1, true},
		{"only apply", []job.PhaseKind{job.PhaseApply}, 0, true},
		{"after apply", []job.PhaseKind{job.PhaseApply, job.PhasePlan}, 1, true},
		{"only plan", []job.PhaseKind{job.PhasePlan}, 0, false},
		{"deliver", []job.PhaseKind{job.PhaseDeliver}, 0, false},
		{"no phase", nil, 0, false},
		{"a negative phase", []job.PhaseKind{job.PhaseApply}, -1, false},
		{"a phase out of range", []job.PhaseKind{job.PhaseApply}, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var j job.Job

			j.Current = tc.current

			for _, kind := range tc.kinds {
				var p job.Phase

				p.Kind = kind
				j.Phases = append(j.Phases, p)
			}

			if got := j.PassedApply(); got != tc.want {
				t.Fatalf("PassedApply() = %t, want %t", got, tc.want)
			}
		})
	}
}

// TestCheckSuccessNeedsAStep proves that a phase whose job has no step for it does
// not succeed, that a phase that the job does not have is refused, and that a
// deliver phase needs its delivery and no step.
//
// Removal test: remove the case for no step, or the range check, from CheckSuccess.
func TestCheckSuccessNeedsAStep(t *testing.T) {
	t.Parallel()

	var j job.Job

	j.Phases = make([]job.Phase, 3)
	j.Phases[0].Kind, j.Phases[1].Kind, j.Phases[2].Kind = job.PhasePlan, job.PhaseApply, job.PhaseDeliver

	for phase := range 2 {
		if err := job.CheckSuccess(&j, phase, 1); !errors.Is(err, job.ErrUnprovenSuccess) {
			t.Errorf("CheckSuccess of the phase %d with no step = %v, want ErrUnprovenSuccess", phase, err)
		}
	}

	for _, phase := range []int{-1, 3} {
		if err := job.CheckSuccess(&j, phase, 1); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("CheckSuccess of the phase %d = %v, want ErrInvalid", phase, err)
		}
	}

	if err := job.CheckSuccess(&j, 2, 1); !errors.Is(err, job.ErrUnprovenSuccess) {
		t.Errorf("CheckSuccess of the deliver phase with no delivery = %v, want ErrUnprovenSuccess", err)
	}

	j.Delivery = new(job.DeliveryResult)

	if err := job.CheckSuccess(&j, 2, 1); err != nil {
		t.Errorf("CheckSuccess of the deliver phase = %v, want nil", err)
	}
}

// TestCheckSuccessCountsEachChangingStep checks that a step that changes nothing
// after the step that changes resources does not hide the change.
func TestCheckSuccessCountsEachChangingStep(t *testing.T) {
	t.Parallel()

	var j job.Job

	j.Phases = make([]job.Phase, 1)
	j.Phases[0].Kind = job.PhaseApply

	for i, name := range []string{"apply", "read"} {
		var (
			s job.Step
			r job.StepRecord
		)

		s.Name, s.Phase, s.ChangesResources = name, job.PhaseApply, i == 0
		r.Name, r.Token, r.StartedAt, r.FinishedAt = name, 1, time.Unix(1, 0), time.Unix(2, 0)

		j.Spec.Steps = append(j.Spec.Steps, s)
		j.Phases[0].Steps = append(j.Phases[0].Steps, r)
	}

	if err := job.CheckSuccess(&j, 0, 1); err != nil {
		t.Errorf("CheckSuccess with a last step that changes nothing = %v, want nil", err)
	}
}

// TestHasApplyPhase proves that the answer reads each phase of the job and never
// the current one.
func TestHasApplyPhase(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		kinds []job.PhaseKind
		want  bool
	}{
		{"plan and apply", []job.PhaseKind{job.PhasePlan, job.PhaseApply}, true},
		{"only apply", []job.PhaseKind{job.PhaseApply}, true},
		{"only plan", []job.PhaseKind{job.PhasePlan}, false},
		{"deliver", []job.PhaseKind{job.PhaseDeliver}, false},
		{"no phase", nil, false},
	} {
		for current := -1; current <= len(tc.kinds); current++ {
			var j job.Job

			j.Current = current

			for _, kind := range tc.kinds {
				var p job.Phase

				p.Kind = kind
				j.Phases = append(j.Phases, p)
			}

			if got := j.HasApplyPhase(); got != tc.want {
				t.Errorf("%s at phase %d: HasApplyPhase() = %t, want %t", tc.name, current, got, tc.want)
			}
		}
	}
}

// TestApplyStepRuns proves which jobs have a running apply step: the current phase is the
// apply phase, and a step of its last claim has a start and no end.
func TestApplyStepRuns(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

	step := func(token int64, started, finished time.Time) job.StepRecord {
		var s job.StepRecord

		s.Token, s.StartedAt, s.FinishedAt = token, started, finished

		return s
	}

	open := step(1, at, time.Time{})

	for _, tc := range []struct {
		name    string
		kind    job.PhaseKind
		current int
		steps   []job.StepRecord
		want    bool
	}{
		{"a step runs", job.PhaseApply, 0, []job.StepRecord{open}, true},
		{"the second step runs", job.PhaseApply, 0, []job.StepRecord{step(1, at, at), open}, true},
		{"the step ended", job.PhaseApply, 0, []job.StepRecord{step(1, at, at)}, false},
		{"no step", job.PhaseApply, 0, nil, false},
		{"a step with no start", job.PhaseApply, 0, []job.StepRecord{step(1, time.Time{}, time.Time{})}, false},
		{"an open step of an earlier claim", job.PhaseApply, 0, []job.StepRecord{open, step(2, at, at)}, false},
		{"an open step before the next claim records one", job.PhaseApply, 0, []job.StepRecord{open}, true},
		{"a plan step", job.PhasePlan, 0, []job.StepRecord{open}, false},
		{"a deliver step", job.PhaseDeliver, 0, []job.StepRecord{open}, false},
		{"a negative phase", job.PhaseApply, -1, []job.StepRecord{open}, false},
		{"a phase out of range", job.PhaseApply, 1, []job.StepRecord{open}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var (
				j job.Job
				p job.Phase
			)

			p.Kind, p.Steps = tc.kind, tc.steps
			j.Phases, j.Current = []job.Phase{p}, tc.current

			if got := j.ApplyStepRuns(); got != tc.want {
				t.Fatalf("ApplyStepRuns() = %t, want %t", got, tc.want)
			}
		})
	}
}

// TestCheckSuccessAsksForThePlanOfThePlanPhase checks that the output of an apply step
// asks for no stored plan, neither in the plan phase nor in the apply phase, and that
// the output of a plan step does so in the plan phase only.
//
// Removal test: remove the check of the phase of the step, or of the kind of the phase,
// from checkDeclaredPlan.
func TestCheckSuccessAsksForThePlanOfThePlanPhase(t *testing.T) {
	t.Parallel()

	kinds := []job.PhaseKind{job.PhasePlan, job.PhaseApply}

	for i, declares := range kinds {
		var j job.Job

		j.Phases = make([]job.Phase, len(kinds))

		for k, kind := range kinds {
			var (
				s job.Step
				r job.StepRecord
			)

			s.Name, s.Phase, s.ChangesResources = string(kind), kind, kind == job.PhaseApply
			r.Name, r.Token, r.StartedAt, r.FinishedAt = s.Name, 1, time.Unix(1, 0), time.Unix(2, 0)

			if kind == declares {
				s.Outputs = []job.Output{{Kind: job.OutputPlanApply, Path: "plan.bin", Args: nil}}
			}

			j.Spec.Steps = append(j.Spec.Steps, s)
			j.Phases[k].Kind, j.Phases[k].Steps = kind, []job.StepRecord{r}
		}

		for phase, kind := range kinds {
			want := i == 0 && phase == 0

			err := job.CheckSuccess(&j, phase, 1)
			if errors.Is(err, job.ErrUnprovenSuccess) != want || (err != nil) != want {
				t.Errorf("the %s step declares a plan: CheckSuccess of the phase %s = %v, want refused = %v",
					declares, kind, err, want)
			}
		}
	}
}

// TestPhaseAttempt keeps the totals of both attempts and the plan ID even
// after the phase moves on to a new plan.
func TestPhaseAttempt(t *testing.T) {
	t.Parallel()

	p := phaseOf(job.PhasePlan, 2, []job.StepRecord{ended("plan", 1)})
	p.StartedAt, p.FinishedAt = time.Unix(10, 0), time.Unix(20, 0)
	first := p.Attempt("state changed", time.Unix(21, 0))
	if first.Plan != "" || first.Claims != 2 || first.Steps != 1 {
		t.Fatalf("first attempt without a stored plan = %+v", first)
	}

	p.Earlier = []job.PhaseAttempt{first}
	p.Claims++
	p.Steps = append(p.Steps, ended("plan", 3))
	p.StateVersion = "sv-2"
	p.StartedAt, p.FinishedAt = time.Unix(30, 0), time.Unix(40, 0)
	p.Plan = new(job.PlanRef)
	p.Plan.ID = "pln-2"

	got := p.Attempt("state changed again", time.Unix(41, 0))
	p.Plan.ID = "pln-3"

	want := job.PhaseAttempt{
		Claims: 3, Steps: 2, Executor: "runner-1", StateVersion: "sv-2", Plan: "pln-2",
		Reason: "state changed again", StartedAt: p.StartedAt, FinishedAt: p.FinishedAt, ReplacedAt: time.Unix(41, 0),
	}
	if got != want {
		t.Fatalf("second attempt = %+v, want %+v", got, want)
	}
}
