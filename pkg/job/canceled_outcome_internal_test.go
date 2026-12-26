package job

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/pkg/audit"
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

	if ev, why := j.afterRelease(EventRelease, ""); ev != EventPhaseFailed || why == "" {
		t.Fatalf("event with a delivery = %s, %q; want %s with a reason", ev, why, EventPhaseFailed)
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
