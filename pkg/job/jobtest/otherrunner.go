package jobtest

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
)

// errRunnersRead is a failed read of the runners.
var errRunnersRead = errors.New("the runners cannot be read")

// fixedOthers answers each question of a claimer for another runner in one way. It keeps the runners that
// each call names as refused.
type fixedOthers struct {
	found bool
	err   error

	mu      sync.Mutex
	refused [][]string
}

func (o *fixedOthers) OtherRunner(_ context.Context, _ string, refused []string, _ *job.Spec) (bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.refused = append(o.refused, slices.Clone(refused))

	return o.found, o.err
}

func (o *fixedOthers) answer(found bool) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.found = found
}

func (o *fixedOthers) calls() [][]string {
	o.mu.Lock()
	defer o.mu.Unlock()

	return slices.Clone(o.refused)
}

// withOthers returns h with a claimer that asks others.
func withOthers(t *testing.T, h Harness, others *fixedOthers) Harness {
	t.Helper()

	c := job.NewClaimer(h.Jobs, h.Durable, h.Namespaces, NoGates{})
	if err := c.UseOtherRunners(others); err != nil {
		t.Fatalf("UseOtherRunners: %v", err)
	}

	h.Claimer = c

	return h
}

// refuse claims the phase of j for owner and releases it with reason.
func refuse(t *testing.T, h Harness, j *job.Job, owner string, reason job.ReleaseReason) {
	t.Helper()

	a := claim(t, h, owner, time.Minute, runnerKind(j))
	if err := h.Claimer.Release(t.Context(), a.Claim, reason); err != nil {
		t.Fatalf("Release of %s with %s = %v", owner, reason, err)
	}
}

// testRefusalOtherRunnerFirst proves that a runner that refused a phase does not
// get it again while another runner can take it, and that the phase records the
// runner, the reason and the time of each refusal.
//
// Removal test: release the phase without the avoided runners, and the runner that
// refused it gets it again.
func testRefusalOtherRunnerFirst(t *testing.T, h Harness) {
	t.Helper()

	others := &fixedOthers{found: true, err: nil, mu: sync.Mutex{}, refused: nil}
	h = withOthers(t, h, others)
	f := setUp(t, h)
	j := dispatched(t, h, f, plannedJob{unit: "", op: job.OperationPlan, steps: nil})

	refuse(t, h, &j, runnerOne, job.ReleaseImagePullFailed)
	noWork(t, h, runnerOne, runnerKind(&j), "of a phase that it refused")

	refuse(t, h, &j, runnerTwo, job.ReleaseSandboxStartFailed)
	noWork(t, h, runnerOne, runnerKind(&j), "of a phase that it refused first")
	noWork(t, h, runnerTwo, runnerKind(&j), "of a phase that it refused last")

	want := [][]string{{runnerOne}, {runnerTwo, runnerOne}}
	if got := others.calls(); !slices.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Fatalf("refused runners of each read = %v, want %v", got, want)
	}

	got := jobOf(t, h, j.ID).Phases[0].Refusals
	if len(got) != 2 || got[0].Runner != runnerOne || got[0].Reason != job.ReleaseImagePullFailed ||
		got[1].Runner != runnerTwo || got[1].Reason != job.ReleaseSandboxStartFailed {
		t.Fatalf("refusals = %+v, want the two runners with their reasons, the oldest first", got)
	}

	// The second refusal keeps both runners away, so the time of the first one ended.
	first, second := got[0], got[1]
	if first.At.IsZero() || !first.OthersFirstUntil.Equal(second.At) ||
		!second.OthersFirstUntil.Equal(second.At.Add(job.OthersFirst)) {
		t.Fatalf("refusals = %+v, want others first for %s after the second one only", got, job.OthersFirst)
	}

	// A give-back is no refusal, and does not end the time.
	refuse(t, h, &j, "runner-three", job.ReleaseGiveBack)
	noWork(t, h, runnerOne, runnerKind(&j), "of a phase that it refused, after a give-back of another runner")

	// The third refusal fails the phase, so no runner leaves it to another one.
	refuse(t, h, &j, "runner-three", job.ReleaseImagePullFailed)

	wantFailedByRefusals(t, h, j.ID)
}

// wantFailedByRefusals fails t unless the third refusal failed the job id, and no refusal
// shows a time for other runners after it.
func wantFailedByRefusals(t *testing.T, h Harness, id job.ID) {
	t.Helper()

	last := jobOf(t, h, id)
	if got := last.Phases[0].Refusals; last.State != job.StateFailed || len(got) != job.MaxRefusals ||
		!got[1].OthersFirstUntil.Equal(got[2].At) || !got[2].OthersFirstUntil.IsZero() {
		t.Fatalf("job after the third refusal = %s, refusals %+v; want failed, and each time ended", last.State, got)
	}
}

// testRefusalNoOtherRunner proves that a refused phase goes back to the same runner
// at once when no other runner can take it, and when the server cannot read the
// runners.
func testRefusalNoOtherRunner(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for i, others := range []*fixedOthers{
		{found: false, err: nil, mu: sync.Mutex{}, refused: nil},
		{found: true, err: errRunnersRead, mu: sync.Mutex{}, refused: nil},
	} {
		with := withOthers(t, h, others)
		j := dispatched(t, with, f, plannedJob{unit: unitName(i), op: job.OperationPlan, steps: nil})

		refuse(t, with, &j, runnerOne, job.ReleaseLauncherExit)

		got := jobOf(t, with, j.ID).Phases[0].Refusals
		if len(got) != 1 || got[0].Runner != runnerOne || !got[0].OthersFirstUntil.IsZero() {
			t.Fatalf("refusals = %+v, want one with no time for other runners", got)
		}

		claim(t, with, runnerOne, time.Minute, runnerKind(&j))
	}
}

// testRefusalEndsAnEarlierTime proves that a refusal ends the time of an earlier one when
// no other runner is left, in the store and in the document of the job. It also proves
// that a runner that refuses two times is one refused runner.
func testRefusalEndsAnEarlierTime(t *testing.T, h Harness) {
	t.Helper()

	others := &fixedOthers{found: true, err: nil, mu: sync.Mutex{}, refused: nil}
	h = withOthers(t, h, others)
	f := setUp(t, h)
	j := dispatched(t, h, f, plannedJob{unit: "", op: job.OperationPlan, steps: nil})

	refuse(t, h, &j, runnerOne, job.ReleaseImagePullFailed)
	others.answer(false)
	refuse(t, h, &j, runnerTwo, job.ReleaseImagePullFailed)

	got := jobOf(t, h, j.ID).Phases[0].Refusals
	if len(got) != 2 || !got[0].OthersFirstUntil.Equal(got[1].At) || !got[1].OthersFirstUntil.IsZero() {
		t.Fatalf("refusals = %+v, want the first time to end at the second refusal", got)
	}

	claim(t, h, runnerOne, time.Minute, runnerKind(&j))

	k := dispatched(t, h, f, plannedJob{unit: unitName(1), op: job.OperationPlan, steps: nil})
	refuse(t, h, &k, runnerOne, job.ReleaseImagePullFailed)
	refuse(t, h, &k, runnerOne, job.ReleaseImagePullFailed)

	if calls := others.calls(); !slices.Equal(calls[len(calls)-1], []string{runnerOne}) {
		t.Fatalf("refused runners after two refusals of one runner = %v, want it one time", calls[len(calls)-1])
	}
}

// testGiveBackAsksNoOtherRunner proves that a release that is no refusal records no
// refusal and keeps the phase from no runner.
func testGiveBackAsksNoOtherRunner(t *testing.T, h Harness) {
	t.Helper()

	others := &fixedOthers{found: true, err: nil, mu: sync.Mutex{}, refused: nil}
	h = withOthers(t, h, others)
	f := setUp(t, h)
	j := dispatched(t, h, f, plannedJob{unit: "", op: job.OperationPlan, steps: nil})

	refuse(t, h, &j, runnerOne, job.ReleaseGiveBack)

	if got := jobOf(t, h, j.ID).Phases[0].Refusals; len(got) != 0 || len(others.calls()) != 0 {
		t.Fatalf("give-back = %+v refusals and %d reads of the runners, want none", got, len(others.calls()))
	}

	claim(t, h, runnerOne, time.Minute, runnerKind(&j))
}

// testAvoidOnOtherEnd sends ends directly to the store that avoid runners in a wrong
// way or name an unknown refusal. The store refuses each with ErrInvalid and changes
// nothing.
func testAvoidOnOtherEnd(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := dispatched(t, h, f, plannedJob{unit: "", op: job.OperationPlan, steps: nil})
	a := claim(t, h, runnerOne, time.Minute, runnerKind(&j))
	before := jobOf(t, h, j.ID)
	good := &durable.Avoidance{Owners: []string{runnerOne}, For: time.Minute}

	noRunner := &durable.Avoidance{Owners: nil, For: time.Minute}
	tooLong := &durable.Avoidance{Owners: []string{runnerOne}, For: durable.MaxAvoidTime + time.Second}

	for _, tt := range []struct {
		name    string
		kind    job.EndKind
		refusal job.ReleaseReason
		avoid   *durable.Avoidance
	}{
		{"a release with no refusal", job.EndRelease, "", good},
		{"a completed phase", job.EndComplete, job.ReleaseLauncherExit, good},
		{"no runner", job.EndRelease, job.ReleaseLauncherExit, noRunner},
		{"a time above the bound", job.EndRelease, job.ReleaseLauncherExit, tooLong},
		{"an unknown reason", job.EndRelease, "because", nil},
		{"a reason of no refusal", job.EndRelease, job.ReleaseGiveBack, nil},
	} {
		c := change(&before, job.EventRelease)
		c.End = &job.OperationEnd{
			Claim:         a.Claim.Claim,
			Kind:          tt.kind,
			Reported:      false,
			LeaseLost:     false,
			Refusal:       tt.refusal,
			Avoid:         tt.avoid,
			Delay:         0,
			Failure:       durable.Failure{Message: "", Final: false, RetryAfter: 0},
			UnstoredState: nil,
			NoPush:        "",
		}

		if _, err := h.Jobs.Apply(t.Context(), c, f.fence, nil); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("release with %s = %v, want ErrInvalid", tt.name, err)
		}
	}

	if got := jobOf(t, h, j.ID); got.Version != before.Version || len(got.Phases[0].Refusals) != 0 {
		t.Fatalf("job after the refused ends = version %d, %d refusals; want version %d, 0", got.Version,
			len(got.Phases[0].Refusals), before.Version)
	}
}
