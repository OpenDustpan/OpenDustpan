package jobtest

import (
	"context"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// noPushMessage is the message of the executor whose push made no commit.
const noPushMessage = "the Git host refused the write"

// noPushCases returns the cases of a direct push that made no commit.
func noPushCases() []recorderCase {
	return []recorderCase{
		{"no push: a canceled push that made no commit ends canceled with the record", testNoPushCanceled},
		{"no push: a push that made no commit with no cancel ends failed with the record", testNoPushFailed},
		{"no push: a claim that cannot know the result changes nothing", testNoPushRefused},
		{"no push: a claim that another one replaced and a stale fence change nothing", testNoPushLost},
		{"no push: the store refuses the record on another end", testNoPushOtherEnd},
	}
}

// ender ends a direct push that made no commit, as job.DurableClaimer does.
type ender interface {
	EndWithoutPush(ctx context.Context, c job.PhaseClaim, cause job.NoPushCause, message string) error
}

// endWithoutPush calls EndWithoutPush under the claim of a, with the claimer of the harness, which
// the write-back executor uses.
func endWithoutPush(t *testing.T, h RecorderHarness, a *job.Assignment, cause job.NoPushCause, message string) error {
	t.Helper()

	e, ok := h.Claimer.(ender)
	if !ok {
		t.Fatalf("the claimer %T of the harness has no EndWithoutPush", h.Claimer)
	}

	return e.EndWithoutPush(t.Context(), a.Claim, cause, message)
}

// pushClaim stores a write-back job of a new unit with the delivery d and claims its phase.
func pushClaim(t *testing.T, h RecorderHarness, f fixture, name string, d job.Delivery) *job.Assignment {
	t.Helper()

	unit, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", name)
	if err != nil {
		t.Fatalf("CreateUnit(%s) = %v", name, err)
	}

	writeBack(t, h.Harness, f, unit, d)

	return claimOf(t, h.Harness, runnerOne, longRenew, job.KindWriteBack)
}

// beginPushAssignment records the begin of the commit under the claim of a.
func beginPushAssignment(t *testing.T, h RecorderHarness, a *job.Assignment) {
	t.Helper()

	if err := h.Recorder.BeginCommit(t.Context(), a.Claim, intentOf(a)); err != nil {
		t.Fatalf("BeginCommit = %v", err)
	}
}

// wantNoPush fails t when j does not have the record of the cause that the claim of a wrote.
func wantNoPush(t *testing.T, j *job.Job, a *job.Assignment, cause job.NoPushCause) {
	t.Helper()

	n := j.NoPush
	if n == nil || n.Cause != cause || n.Token != a.Claim.Claim.Token || n.At.IsZero() {
		t.Fatalf("record of no push = %+v, want the cause %s of the claim %d and a time", n, cause, a.Claim.Claim.Token)
	}
}

func testNoPushCanceled(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)

	for _, cause := range []job.NoPushCause{job.NoPushNotSent, job.NoPushRefused} {
		a := pushClaim(t, h, f, "unit-"+string(cause), job.DeliveryDirectPush)
		beginPushAssignment(t, h, a)

		c := change(new(jobOf(t, h.Harness, a.Claim.Job)), job.EventCancel)
		c.Reason = "canceled by ada"
		apply(t, h.Harness, f, c)

		if err := endWithoutPush(t, h, a, cause, noPushMessage); err != nil {
			t.Fatalf("EndWithoutPush(%s) of a canceling job = %v", cause, err)
		}

		j := jobOf(t, h.Harness, a.Claim.Job)
		wantNoPush(t, &j, a, cause)

		if j.State != job.StateCanceled || j.Reason != "canceled by ada" {
			t.Fatalf("job = %s with the reason %q, want canceled with the reason of the cancel", j.State, j.Reason)
		}

		if op := opState(t, h.Harness, a.Claim); op.State != durable.StateCanceled {
			t.Fatalf("operation = %s, want canceled", op.State)
		}

		if got, _, ok := j.PushResult(); !ok || got != job.PushNotMade {
			t.Fatalf("push result = %q, %t, want %s", got, ok, job.PushNotMade)
		}

		wantClaimAfterNoPush(t, h.Harness, f, &j)
	}
}

func testNoPushFailed(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := pushClaim(t, h, f, "unit-0", job.DeliveryDirectPush)
	beginPushAssignment(t, h, a)

	if err := endWithoutPush(t, h, a, job.NoPushRefused, noPushMessage); err != nil {
		t.Fatalf("EndWithoutPush of a running job = %v", err)
	}

	j := jobOf(t, h.Harness, a.Claim.Job)
	wantNoPush(t, &j, a, job.NoPushRefused)

	if j.State != job.StateFailed || j.Reason != noPushMessage {
		t.Fatalf("job = %s with the reason %q, want failed with %q", j.State, j.Reason, noPushMessage)
	}

	if op := opState(t, h.Harness, a.Claim); op.State != durable.StateFailed {
		t.Fatalf("operation = %s, want failed", op.State)
	}

	wantClaimAfterNoPush(t, h.Harness, f, &j)
}

// A direct push writes to Git. Its commit record must not leave the unit
// with a change hold that blocks the next phase that can change resources.
func wantClaimAfterNoPush(t *testing.T, h Harness, f fixture, ended *job.Job) {
	t.Helper()

	f.unit = ended.Spec.Unit
	next := dispatched(t, h, f, plannedJob{unit: "", op: job.OperationRefresh, steps: changeSteps()})
	a := claimOf(t, h, runnerOne, longRenew, runnerKind(&next))
	if a.Claim.Job != next.ID {
		t.Fatalf("claim after %s = %s, want refresh %s", ended.ID, a.Claim.Job, next.ID)
	}
}

// claimsNoPush is what a claim says about its push.
type claimsNoPush struct {
	cause   job.NoPushCause
	message string
}

// refusedPush returns the words of a claim whose push the Git host refused.
func refusedPush() claimsNoPush {
	return claimsNoPush{cause: job.NoPushRefused, message: noPushMessage}
}

// wantNoRecord calls EndWithoutPush with says under the claim of a, and fails t unless it returns
// want and leaves the job as it is.
func wantNoRecord(t *testing.T, h RecorderHarness, a *job.Assignment, says claimsNoPush, want error) {
	t.Helper()

	before := jobOf(t, h.Harness, a.Claim.Job)

	if err := endWithoutPush(t, h, a, says.cause, says.message); !errors.Is(err, want) {
		t.Fatalf("EndWithoutPush(%q) = %v, want %v", says.cause, err, want)
	}

	wantUnchanged(t, h, &before)
}

// wantUnchanged fails t when the stored job is not before, or has a record of no push.
func wantUnchanged(t *testing.T, h RecorderHarness, before *job.Job) {
	t.Helper()

	got := jobOf(t, h.Harness, before.ID)
	if got.Version != before.Version || got.State != before.State || got.NoPush != nil {
		t.Fatalf("job = version %d, %s, %+v; want version %d, %s and no record of no push", got.Version, got.State,
			got.NoPush, before.Version, before.State)
	}
}

// testNoPushRefused sends each record that a claim cannot prove. A false one would say that
// nothing changed while the commit is on the branch.
func testNoPushRefused(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)

	for name, tt := range map[string]struct {
		delivery job.Delivery
		cause    job.NoPushCause
		message  string
		prepare  func(a *job.Assignment)
	}{
		"review": {job.DeliveryReviewRequest, job.NoPushRefused, noPushMessage, func(a *job.Assignment) {
			beginPushAssignment(t, h, a)
		}},
		"not-begun": {job.DeliveryDirectPush, job.NoPushNotSent, noPushMessage, func(*job.Assignment) {}},
		"cause": {job.DeliveryDirectPush, "lost", noPushMessage, func(a *job.Assignment) {
			beginPushAssignment(t, h, a)
		}},
		"no-cause": {job.DeliveryDirectPush, "", noPushMessage, func(a *job.Assignment) {
			beginPushAssignment(t, h, a)
		}},
		"no-message": {job.DeliveryDirectPush, job.NoPushRefused, "", func(a *job.Assignment) {
			beginPushAssignment(t, h, a)
		}},
		"long-message": {
			job.DeliveryDirectPush, job.NoPushRefused, strings.Repeat("a", longReason),
			func(a *job.Assignment) { beginPushAssignment(t, h, a) },
		},
		"commit-made": {job.DeliveryDirectPush, job.NoPushRefused, noPushMessage, func(a *job.Assignment) {
			beginPushAssignment(t, h, a)
			mustEnd(t, h, a, job.WriteBackStepCommit, 0)
		}},
		"delivered": {job.DeliveryDirectPush, job.NoPushRefused, noPushMessage, func(a *job.Assignment) {
			beginPushAssignment(t, h, a)

			if err := h.Recorder.Delivered(t.Context(), a.Claim, delivered(commitDef, job.DeliveryDirectPush)); err != nil {
				t.Fatalf("Delivered = %v", err)
			}
		}},
	} {
		a := pushClaim(t, h, f, "unit-"+name, tt.delivery)
		tt.prepare(a)
		wantNoRecord(t, h, a, claimsNoPush{cause: tt.cause, message: tt.message}, job.ErrInvalid)

		cancelJob(t, h.Harness, f, a.Claim.Job)
		wantNoRecord(t, h, a, claimsNoPush{cause: tt.cause, message: tt.message}, job.ErrInvalid)
	}
}

func testNoPushLost(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	first := pushClaim(t, h, f, "unit-0", job.DeliveryDirectPush)
	beginPushAssignment(t, h, first)
	lapse(t, h.Harness, first)

	second, err := claimAgainOf(t, h.Harness, runnerTwo, job.KindWriteBack)
	if err != nil {
		t.Fatalf("takeover = %v", err)
	}

	// The first claim began the push, but it is no longer live.
	wantNoRecord(t, h, first, refusedPush(), job.ErrClaimLost)

	// The second claim is live, but it does not know what the call of the first one did.
	wantNoRecord(t, h, second, refusedPush(), job.ErrInvalid)
	beginPushAssignment(t, h, second)
	wantNoRecord(t, h, second, refusedPush(), job.ErrInvalid)

	cancelJob(t, h.Harness, f, second.Claim.Job)

	if err = h.Claimer.Release(t.Context(), second.Claim, job.ReleaseGiveBack); err != nil {
		t.Fatalf("Release = %v", err)
	}

	j := jobOf(t, h.Harness, second.Claim.Job)
	if got, _, ok := j.PushResult(); j.State != job.StateFailed || !ok || got != job.PushNotKnown {
		t.Fatalf("job = %s with the push result %q, want failed and %s", j.State, got, job.PushNotKnown)
	}

	fenced := pushClaim(t, h, f, "unit-1", job.DeliveryDirectPush)
	beginPushAssignment(t, h, fenced)

	if _, err = h.Domain.BumpFence(t.Context(), fenced.Claim.Fence); err != nil {
		t.Fatalf("BumpFence = %v", err)
	}

	wantNoRecord(t, h, fenced, refusedPush(), namespace.ErrFenced)
}

// testNoPushOtherEnd sends the record directly to the store, without the checks of the claimer.
func testNoPushOtherEnd(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := pushClaim(t, h, f, "unit-0", job.DeliveryDirectPush)

	send := func(what string, ev job.Event, spoil func(e *job.OperationEnd)) {
		t.Helper()

		before := jobOf(t, h.Harness, a.Claim.Job)
		c := change(&before, ev)
		c.Reason = noPushMessage

		kind := job.EndFail
		if ev == job.EventRelease {
			kind = job.EndRelease
		}

		c.End = endOf(a.Claim, kind)
		if kind == job.EndRelease {
			c.End.Failure = durable.Failure{Message: "", Final: false, RetryAfter: 0}
		}

		c.End.NoPush = job.NoPushRefused
		spoil(c.End)

		if _, err := h.Jobs.Apply(t.Context(), c, f.fence, nil); !errors.Is(err, job.ErrInvalid) {
			t.Fatalf("%s = %v, want ErrInvalid", what, err)
		}

		wantUnchanged(t, h, &before)
	}
	same := func(*job.OperationEnd) {}

	send("a push that did not begin", job.EventPhaseFailed, same)
	beginPushAssignment(t, h, a)
	send("a release of a running job", job.EventRelease, same)
	send("an unknown cause", job.EventPhaseFailed, func(e *job.OperationEnd) { e.NoPush = "lost" })
	send("the end of a success", job.EventPhaseFailed, func(e *job.OperationEnd) { e.Kind = job.EndComplete })
	send("a refused claim", job.EventPhaseFailed, func(e *job.OperationEnd) { e.Refusal = job.ReleaseLauncherExit })
	mustEnd(t, h, a, job.WriteBackStepCommit, 0)
	send("a commit that ended", job.EventPhaseFailed, same)
}
