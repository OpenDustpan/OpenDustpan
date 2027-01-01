package job

import (
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
)

// TestChangeBegan checks that only the records of the server decide whether a change
// began, and that a record that the server cannot explain counts as a change.
func TestChangeBegan(t *testing.T) {
	t.Parallel()

	var read, write Step

	read.Name = "plan"
	write.Name, write.ChangesResources = "apply", true

	phase := func(kind PhaseKind, steps ...string) Phase {
		var p Phase

		p.Kind = kind

		for _, name := range steps {
			var r StepRecord

			r.Name = name
			p.Steps = append(p.Steps, r)
		}

		return p
	}

	for _, tc := range []struct {
		name    string
		phases  []Phase
		current int
		want    bool
	}{
		{"no step began", []Phase{phase(PhasePlan)}, 0, false},
		{"a step that changes nothing", []Phase{phase(PhasePlan, "plan")}, 0, false},
		{"a step that changes resources", []Phase{phase(PhaseApply, "plan", "apply")}, 0, true},
		{"a change in an earlier phase", []Phase{phase(PhaseApply, "apply"), phase(PhasePlan)}, 1, true},
		{"the apply phase before its change", []Phase{phase(PhasePlan, "plan"), phase(PhaseApply, "plan")}, 1, false},
		{"an apply phase with no record", []Phase{phase(PhasePlan, "plan"), phase(PhaseApply)}, 1, true},
		{"an unknown kind of phase with no record", []Phase{phase("later")}, 0, true},
		{"an unknown step", []Phase{phase(PhasePlan, "other")}, 0, true},
		{"a deliver phase", []Phase{phase(PhaseDeliver)}, 0, true},
		{"a deliver phase with a step that changes nothing", []Phase{phase(PhaseDeliver, "plan")}, 0, true},
		{"a deliver phase that began its commit", []Phase{phase(PhaseDeliver, WriteBackStepCommit)}, 0, true},
		{"no phase", nil, 0, true},
		{"a phase out of range", []Phase{phase(PhasePlan)}, 1, true},
		{"a negative phase", []Phase{phase(PhasePlan)}, -1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var j Job

			j.Spec.Steps, j.Phases, j.Current = []Step{read, write}, tc.phases, tc.current

			if got := j.ChangeBegan(); got != tc.want {
				t.Fatalf("ChangeBegan() = %t, want %t", got, tc.want)
			}
		})
	}
}

// TestCommitOfAReviewRequestIsNoChange checks that a job whose commit is only on its own
// branch ends canceled, and that no other delivery, step or phase gets this rule.
func TestCommitOfAReviewRequestIsNoChange(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		delivery Delivery
		kind     PhaseKind
		intent   bool
		step     string
		want     Event
	}{
		{"commit of a review request", DeliveryReviewRequest, PhaseDeliver, true, WriteBackStepCommit, EventRelease},
		{
			"commit with no stored intent", DeliveryReviewRequest, PhaseDeliver, false, WriteBackStepCommit,
			EventPhaseFailed,
		},
		{
			"commit in a phase that delivers nothing", DeliveryReviewRequest, PhaseApply, true, WriteBackStepCommit,
			EventPhaseFailed,
		},
		// A person can merge the review request before the server records it.
		{
			"open of a review request", DeliveryReviewRequest, PhaseDeliver, true, WriteBackStepReview,
			EventPhaseFailed,
		},
		{"unknown step of a review request", DeliveryReviewRequest, PhaseDeliver, true, "other", EventPhaseFailed},
		{"commit of a direct push", DeliveryDirectPush, PhaseDeliver, false, WriteBackStepCommit, EventPhaseFailed},
		{"commit of an unknown delivery", "later", PhaseDeliver, true, WriteBackStepCommit, EventPhaseFailed},
		{"commit with no delivery", "", PhaseDeliver, true, WriteBackStepCommit, EventPhaseFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var (
				j  Job
				ph Phase
				r  StepRecord
			)

			r.Name = tc.step
			ph.Kind, ph.Steps = tc.kind, []StepRecord{r}
			j.State, j.Phases, j.Spec.Delivery = StateCanceling, []Phase{ph}, tc.delivery

			if tc.intent {
				j.Intent = new(DeliveryIntent)
			}

			if ev, _ := j.afterRelease(EventRelease, ""); ev != tc.want {
				t.Fatalf("event = %s, want %s", ev, tc.want)
			}

			// The executor said that the phase failed, so nobody knows what it did.
			if tc.kind == PhaseDeliver && !j.ChangeBegan() {
				t.Fatal("ChangeBegan() = false for a deliver phase, want true")
			}
		})
	}
}

// TestADeliveryIsAChange checks that a recorded delivery counts with no step record.
func TestADeliveryIsAChange(t *testing.T) {
	t.Parallel()

	var (
		j  Job
		ph Phase
	)

	ph.Kind = PhaseDeliver
	j.State, j.Phases = StateCanceling, []Phase{ph}

	if ev, _ := j.afterRelease(EventRelease, ""); ev != EventRelease {
		t.Fatalf("event with no delivery = %s, want %s", ev, EventRelease)
	}

	j.Delivery = new(DeliveryResult)

	if ev, _ := j.afterRelease(EventRelease, ""); ev != EventDelivered {
		t.Fatalf("event with a delivery = %s, want %s", ev, EventDelivered)
	}

	var claim durable.Claim

	if end := releaseEnd(&j, 0, claim).operation; end.Kind != EndComplete {
		t.Fatalf("end of the operation with a delivery = %s, want %s", end.Kind, EndComplete)
	}

	// The delivery of another phase does not end this one as delivered.
	j.Phases[0].Kind = PhaseApply

	if ev, why := j.afterRelease(EventRelease, ""); ev != EventPhaseFailed || why == "" {
		t.Fatalf("event in another phase = %s, %q; want %s with a reason", ev, why, EventPhaseFailed)
	}

	j.State, j.Phases[0].Kind = StateRunning, PhaseDeliver

	if ev, _ := j.failedPhase("stopped"); ev != EventPhaseFailed {
		t.Fatalf("failed phase with no cancel = %s, want %s", ev, EventPhaseFailed)
	}
}

// TestFailedPhaseKeepsTheMessage checks that the reason of an unknown delivery has the text
// to search for and the message of the executor, also when that message is hostile.
func TestFailedPhaseKeepsTheMessage(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("b", maxBranchLen)

	for _, tc := range []struct {
		delivery Delivery
		step     string
		branch   string
		search   string
	}{
		{DeliveryDirectPush, WriteBackStepCommit, long, `"Dustpan-Job: job-1"`},
		{DeliveryReviewRequest, WriteBackStepReview, long, `"` + long + `"`},
		// The quotation makes each of these characters 6 characters long.
		{DeliveryReviewRequest, WriteBackStepReview, strings.Repeat("\ue000", maxBranchLen/3), "from the branch of the job."},
	} {
		var (
			j  Job
			ph Phase
			r  StepRecord
		)

		r.Name = tc.step
		ph.Kind, ph.Steps = PhaseDeliver, []StepRecord{r}
		j.ID, j.State, j.Phases, j.Spec.Delivery = "job-1", StateCanceling, []Phase{ph}, tc.delivery
		j.Intent = &DeliveryIntent{Branch: tc.branch, Changes: "sha256:c0ffee"}

		if err := j.Intent.Validate(); err != nil {
			t.Fatalf("the intent of the test is not valid: %v", err)
		}

		ev, why := j.failedPhase("the host\nrefused\u202e https://u:p@h" + strings.Repeat("é", 4*audit.MaxReasonLen))
		if ev != EventPhaseFailed || !strings.Contains(why, tc.search) ||
			!strings.Contains(why, "The executor said: the host?refused? https://redacted@h") {
			t.Errorf("%s: failedPhase() = %s, %q; want the text %s and the message", tc.delivery, ev, why, tc.search)
		}

		if n := utf8.RuneCountInString(why); n != audit.MaxReasonLen {
			t.Errorf("%s: the reason has %d characters, want %d", tc.delivery, n, audit.MaxReasonLen)
		}
	}
}

// TestDeliveryUnknown checks that the reason names what to search for, and that it never
// says that the commit or the review request exists.
func TestDeliveryUnknown(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		delivery  Delivery
		intent    bool
		delivered bool
		step      string
		want      string
	}{
		{"direct push", DeliveryDirectPush, true, false, WriteBackStepCommit, `"Dustpan-Job: job-1"`},
		{"direct push that did not begin", DeliveryDirectPush, false, false, "", ""},
		{"direct push with a delivery", DeliveryDirectPush, true, true, WriteBackStepCommit, ""},
		{"open of a review request", DeliveryReviewRequest, true, false, WriteBackStepReview, `"dustpan/job-1"`},
		{"commit of a review request", DeliveryReviewRequest, true, false, WriteBackStepCommit, ""},
		{"review request with a delivery", DeliveryReviewRequest, true, true, WriteBackStepReview, ""},
		{"review request with no intent", DeliveryReviewRequest, false, false, WriteBackStepReview, ""},
		{"no delivery", "", true, false, WriteBackStepReview, ""},
	} {
		var (
			j  Job
			ph Phase
			r  StepRecord
		)

		r.Name = tc.step
		ph.Kind, ph.Steps = PhaseDeliver, []StepRecord{r}
		j.ID, j.State, j.Phases, j.Spec.Delivery = "job-1", StateCanceling, []Phase{ph}, tc.delivery

		if tc.intent {
			j.Intent = &DeliveryIntent{Branch: "dustpan/job-1", Changes: "sha256:c0ffee"}
		}

		if tc.delivered {
			j.Delivery = new(DeliveryResult)
		}

		got := j.deliveryUnknown()
		if (got == "") != (tc.want == "") || !strings.Contains(got, tc.want) ||
			got != "" && !strings.Contains(got, "It is not known") {
			t.Errorf("%s: deliveryUnknown() = %q, want a text with %q", tc.name, got, tc.want)
		}
	}
}

// TestNoPushHidesOnlyTheCommit checks what the record of a push with no commit leaves as a change.
func TestNoPushHidesOnlyTheCommit(t *testing.T) {
	t.Parallel()

	for step, want := range map[string]bool{WriteBackStepCommit: false, WriteBackStepReview: true, "other": true} {
		var (
			j  Job
			ph Phase
			r  StepRecord
		)

		r.Name = step
		ph.Kind, ph.Steps = PhaseDeliver, []StepRecord{r}
		j.State, j.Phases, j.Spec.Delivery = StateCanceling, []Phase{ph}, DeliveryDirectPush
		j.Intent, j.NoPush = new(DeliveryIntent), new(NoPush)

		if _, got := j.recordedChange(); got != want {
			t.Errorf("recordedChange with the step %q = %t, want %t", step, got, want)
		}
	}
}

// TestBeginCommitRefusesAJobWithNoPush checks that no commit begins on a job whose record says that its
// push made none.
func TestBeginCommitRefusesAJobWithNoPush(t *testing.T) {
	t.Parallel()

	var (
		j  Job
		ph Phase
	)

	ph.Kind = PhaseDeliver
	j.State, j.Phases, j.Spec.Executor = StateRunning, []Phase{ph}, ExecutorWriteBack
	key := StepKey{Phase: 0, Token: 1, Name: WriteBackStepCommit, LateAt: time.Time{}}
	in := DeliveryIntent{Branch: "main", Changes: "sha256:aa"}
	refused := j
	refused.Phases, refused.NoPush = []Phase{ph}, new(NoPush)

	if _, err := BeginCommitRecord(&refused, key, in, time.Unix(1, 0)); !errors.Is(err, ErrInvalid) {
		t.Errorf("BeginCommitRecord with a record of no push = %v, want ErrInvalid", err)
	}

	if ok, err := BeginCommitRecord(&j, key, in, time.Unix(1, 0)); err != nil || !ok {
		t.Errorf("BeginCommitRecord = %t, %v, want a begin", ok, err)
	}
}

// TestCancelReason checks the text that a canceled job shows, also for a subject and a
// reason that no check saw before.
func TestCancelReason(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 12, 22, 11, 0, 0, 0, time.FixedZone("CET", 3600))
	long := strings.Repeat("é", 4*audit.MaxReasonLen)

	for _, tc := range []struct{ name, subject, reason, want string }{
		{"with a reason", "alice", "wrong branch", "canceled by alice at 2026-12-22T10:00:00Z: wrong branch"},
		{"with no reason", "alice", "", "canceled by alice at 2026-12-22T10:00:00Z"},
		{"line breaks", "al\nice", "a\r\nb", "canceled by al?ice at 2026-12-22T10:00:00Z: a??b"},
		{
			"a long subject", long, "why",
			"canceled by " + strings.Repeat("é", maxCancelSubject) + " at 2026-12-22T10:00:00Z: why",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := cancelReason(tc.subject, at, tc.reason); got != tc.want {
				t.Fatalf("cancelReason() = %q, want %q", got, tc.want)
			}
		})
	}

	if got := cancelReason("alice", at, long); utf8.RuneCountInString(got) != audit.MaxReasonLen {
		t.Fatalf("a long reason gives %d characters, want %d", utf8.RuneCountInString(got), audit.MaxReasonLen)
	}
}
