package jobtest

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// longReason is a length that no audit entry accepts for a reason.
const longReason = 1 << 16

// someChanges is the hash of the changes of an intent.
const someChanges = "sha256:c0ffee"

// cleanupCases returns the cases of BeginCommit and SetCleanup.
func cleanupCases() []recorderCase {
	return append(noPushCases(), []recorderCase{
		{"commit: the begin stores the intent and the step together", testBeginCommit},
		{"commit: a gate during a wait does not hide a push", testPostponeGate},
		{"commit: many gates end a job, and the next job runs", testManyGates},
		{"commit: an intent that is not valid, or a phase of a runner, is ErrInvalid", testBeginCommitInvalid},
		{"commit: a lost claim, a stale fence and a cancel store no intent", testBeginCommitRefused},
		{"commit: a cancel of a direct push that began says that the commit can exist", testCanceledPush},
		{"commit: a cancel of a delivery that waits for its next claim checks the record", testCancelWaiting},
		{"commit: the expiry of a direct push that began says that the commit can exist", testExpiredPush},
		{"commit: the reconcile ends a canceled push whose operation is lost", testReconcileLostPush},
		{"cleanup: the result is stored with its audit entries, one time", testSetCleanup},
		{"cleanup: a job with nothing to clean up is ErrInvalid", testSetCleanupInvalid},
		{"cleanup: a stale fence and an entry of another namespace change nothing", testSetCleanupFenced},
	}...)
}

// intentOf returns a valid intent for the job of a.
func intentOf(a *job.Assignment) job.DeliveryIntent {
	return job.DeliveryIntent{Branch: "dustpan/" + string(a.Claim.Job), Changes: someChanges}
}

// wantIntent fails t when the job of a does not have the intent want, or has
// a record of the commit step without an intent.
func wantIntent(t *testing.T, h RecorderHarness, a *job.Assignment, want *job.DeliveryIntent) {
	t.Helper()

	j := jobOf(t, h.Harness, a.Claim.Job)

	if (j.Intent == nil) != (want == nil) || want != nil && *j.Intent != *want {
		t.Fatalf("intent = %+v, want %+v", j.Intent, want)
	}

	steps := 0
	if want != nil {
		steps = 1
	}

	if got := j.Phases[0].Steps; len(got) != steps || steps == 1 && got[0].Name != job.WriteBackStepCommit {
		t.Fatalf("step records = %+v, want %d of the commit", got, steps)
	}
}

// reviewClaim stores a write-back job with a review request for a new unit, and
// claims its deliver phase.
func reviewClaim(t *testing.T, h RecorderHarness, f fixture, name string) *job.Assignment {
	t.Helper()

	unit, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", name)
	if err != nil {
		t.Fatalf("CreateUnit(%s) = %v", name, err)
	}

	writeBack(t, h.Harness, f, unit, job.DeliveryReviewRequest)

	return claimOf(t, h.Harness, runnerOne, longRenew, job.KindWriteBack)
}

func testBeginCommit(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	first := reviewClaim(t, h, f, "unit-0")
	want := intentOf(first)

	wantIntent(t, h, first, nil)

	if err := h.Recorder.BeginCommit(t.Context(), first.Claim, want); err != nil {
		t.Fatalf("BeginCommit = %v", err)
	}

	wantIntent(t, h, first, &want)
	version := jobOf(t, h.Harness, first.Claim.Job).Version

	if err := h.Recorder.BeginCommit(t.Context(), first.Claim, want); err != nil {
		t.Fatalf("second BeginCommit = %v", err)
	}

	if got := jobOf(t, h.Harness, first.Claim.Job).Version; got != version {
		t.Fatalf("a second BeginCommit changed the job: version %d, want %d", got, version)
	}

	lapse(t, h.Harness, first)

	second, err := claimAgainOf(t, h.Harness, runnerTwo, job.KindWriteBack)
	if err != nil {
		t.Fatalf("takeover = %v", err)
	}

	other := want
	other.Changes = "sha256:0"

	if err := h.Recorder.BeginCommit(t.Context(), second.Claim, other); !errors.Is(err, job.ErrConflict) {
		t.Fatalf("BeginCommit with another digest after a takeover = %v, want ErrConflict", err)
	}

	wantIntent(t, h, second, &want)

	if err := h.Recorder.BeginCommit(t.Context(), second.Claim, want); err != nil {
		t.Fatalf("BeginCommit with the same intent after a takeover = %v", err)
	}
}

func testBeginCommitInvalid(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := reviewClaim(t, h, f, "unit-0")
	valid := intentOf(a)

	const tooLong = 4096

	for name, in := range map[string]job.DeliveryIntent{
		"no branch":                    {Branch: "", Changes: valid.Changes},
		"no digest":                    {Branch: valid.Branch, Changes: ""},
		"a branch that is too long":    {Branch: strings.Repeat("a", tooLong), Changes: valid.Changes},
		"a digest that is too long":    {Branch: valid.Branch, Changes: strings.Repeat("a", tooLong)},
		"a line break in the branch":   {Branch: valid.Branch + "\n", Changes: valid.Changes},
		"an escape code in the digest": {Branch: valid.Branch, Changes: "\x1b[2J"},
	} {
		if err := h.Recorder.BeginCommit(t.Context(), a.Claim, in); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("BeginCommit with %s = %v, want ErrInvalid", name, err)
		}
	}

	wantIntent(t, h, a, nil)

	plan := openPlan(t, h, f, "unit-1")
	if err := h.Recorder.BeginCommit(t.Context(), plan.Claim, valid); !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("BeginCommit in a plan phase = %v, want ErrInvalid", err)
	}

	wantIntent(t, h, plan, nil)
}

func testBeginCommitRefused(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	lost := reviewClaim(t, h, f, "unit-0")
	lapse(t, h.Harness, lost)

	if _, err := claimAgainOf(t, h.Harness, runnerTwo, job.KindWriteBack); err != nil {
		t.Fatalf("takeover = %v", err)
	}

	if err := h.Recorder.BeginCommit(t.Context(), lost.Claim, intentOf(lost)); !errors.Is(err, job.ErrClaimLost) {
		t.Fatalf("BeginCommit by a replaced claim = %v, want ErrClaimLost", err)
	}

	wantIntent(t, h, lost, nil)

	canceled := reviewClaim(t, h, f, "unit-1")
	stored := jobOf(t, h.Harness, canceled.Claim.Job)
	apply(t, h.Harness, f, change(&stored, job.EventCancel))

	err := h.Recorder.BeginCommit(t.Context(), canceled.Claim, intentOf(canceled))
	if !errors.Is(err, job.ErrCanceled) {
		t.Fatalf("BeginCommit during a cancel = %v, want ErrCanceled", err)
	}

	wantIntent(t, h, canceled, nil)

	fenced := reviewClaim(t, h, f, "unit-2")

	if _, err = h.Domain.BumpFence(t.Context(), fenced.Claim.Fence); err != nil {
		t.Fatalf("BumpFence = %v", err)
	}

	err = h.Recorder.BeginCommit(t.Context(), fenced.Claim, intentOf(fenced))
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("BeginCommit with a stale fence = %v, want ErrFenced", err)
	}

	wantIntent(t, h, fenced, nil)
}

// testCanceledPush cancels write-back jobs whose deliver phase ends with no
// record of a delivery. Only a direct push that began ends failed, and has the
// reason with the trailer. The commit of a review request is only on the
// branch of the job, and the server starts its cleanup, so that job ends canceled.
func testCanceledPush(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)

	for _, tc := range []canceledPush{
		{"push-given-back", job.DeliveryDirectPush, true, pushGivenBack, true},
		{"push-postponed", job.DeliveryDirectPush, true, pushPostponed, true},
		{"push-lost", job.DeliveryDirectPush, true, pushLost, true},
		{"push-failed", job.DeliveryDirectPush, true, pushFailed, true},
		{"push-not-begun", job.DeliveryDirectPush, false, pushGivenBack, false},
		{"review-request", job.DeliveryReviewRequest, true, pushGivenBack, false},
	} {
		j := tc.cancel(t, h, f)

		got := strings.Contains(j.Reason, job.TrailerJob+": "+string(j.ID))

		state := job.StateCanceled
		if tc.want {
			state = job.StateFailed
		}

		if tc.end == pushFailed && !strings.Contains(j.Reason, "stopped") {
			t.Fatalf("%s: reason = %q, want also the message of the executor", tc.name, j.Reason)
		}

		if j.State != state || got != tc.want {
			t.Fatalf("%s: job = %s with the reason %q, want %s and the trailer: %t", tc.name, j.State, j.Reason,
				state, tc.want)
		}
	}
}

// waitingCancel is one job of testCancelWaiting. Its executor began the steps, recorded
// its delivery when delivered is true, and gave the phase back.
type waitingCancel struct {
	name      string
	delivery  job.Delivery
	steps     []string
	delivered bool
	want      job.State
}

// testCancelWaiting cancels jobs whose executor gave back the deliver phase. No executor
// looks for the change any more, so a push or a review request that began ends the job
// failed unless the direct push is already on record. A recorded push refuses
// the cancel. The commit of a review request alone is only on the branch of the job.
func testCancelWaiting(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	commit, review := job.WriteBackStepCommit, job.WriteBackStepReview

	for _, tc := range []waitingCancel{
		{"push-not-begun", job.DeliveryDirectPush, nil, false, job.StateCanceled},
		{"push-begun", job.DeliveryDirectPush, []string{commit}, false, job.StateFailed},
		{"review-commit", job.DeliveryReviewRequest, []string{commit}, false, job.StateCanceled},
		{"review-open", job.DeliveryReviewRequest, []string{commit, review}, false, job.StateFailed},
		{"review-recorded", job.DeliveryReviewRequest, []string{commit, review}, true, job.StateFailed},
		{"push-recorded", job.DeliveryDirectPush, []string{commit}, true, job.StateDispatched},
	} {
		tc.run(t, h, f)
	}
}

func (tc waitingCancel) run(t *testing.T, h RecorderHarness, f fixture) {
	t.Helper()

	unit, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", tc.name)
	if err != nil {
		t.Fatalf("CreateUnit(%s) = %v", tc.name, err)
	}

	writeBack(t, h.Harness, f, unit, tc.delivery)
	a := claimOf(t, h.Harness, runnerOne, longRenew, job.KindWriteBack)
	tc.record(t, h, a)

	if err = h.Claimer.Release(t.Context(), a.Claim, job.ReleaseGiveBack); err != nil {
		t.Fatalf("%s: Release = %v", tc.name, err)
	}

	if tc.delivered && tc.delivery == job.DeliveryDirectPush {
		checkRecordedPush(t, h, f, a.Claim.Job)

		return
	}

	got := cancelJob(t, h.Harness, f, a.Claim.Job)
	if stored := jobOf(t, h.Harness, a.Claim.Job); got.State != tc.want || stored.State != tc.want {
		t.Fatalf("%s: job after the cancel = %s, stored %s; want %s", tc.name, got.State, stored.State, tc.want)
	}

	noWork(t, h.Harness, runnerTwo, job.KindWriteBack, "after the cancel of "+tc.name)

	if tc.delivery == job.DeliveryReviewRequest && !followUp(t, h.Harness, a.Claim.Job, job.KindAbandon) {
		t.Fatalf("%s: the cancel started no %s operation", tc.name, job.KindAbandon)
	}
}

func checkRecordedPush(t *testing.T, h RecorderHarness, f fixture, id job.ID) {
	t.Helper()

	cur := jobOf(t, h.Harness, id)
	_, err := h.Jobs.Apply(
		t.Context(),
		change(&cur, job.EventCancel),
		f.fence,
		[]audit.Entry{entry(cur.Spec.Unit, job.ActionJobCancel)},
	)
	if !errors.Is(err, job.ErrDelivered) {
		t.Fatalf("cancel after the direct push = %v, want ErrDelivered", err)
	}

	if stored := jobOf(t, h.Harness, cur.ID); stored.Version != cur.Version || stored.State != job.StateDispatched {
		t.Fatalf("refused cancel changed job %s to version %d in %s", cur.ID, stored.Version, stored.State)
	}

	next := claimOf(t, h.Harness, runnerTwo, longRenew, job.KindWriteBack)
	if next.Claim.Job != id {
		t.Fatalf("next claim = %s, want %s", next.Claim.Job, id)
	}

	if err := h.Claimer.Finish(t.Context(), next.Claim, succeeded()); err != nil {
		t.Fatalf("finish the recorded push: %v", err)
	}

	got := jobOf(t, h.Harness, id)
	if got.State != job.StateAwaitingState || got.Delivery == nil ||
		got.Delivery.Commit != commitDef {
		t.Fatalf("job after the next claim = %s, want awaiting-state with the recorded commit", got.State)
	}
}

// record writes the steps and the delivery of tc under the claim of a.
func (tc waitingCancel) record(t *testing.T, h RecorderHarness, a *job.Assignment) {
	t.Helper()

	for _, step := range tc.steps {
		var err error
		if step == job.WriteBackStepCommit {
			err = h.Recorder.BeginCommit(t.Context(), a.Claim, intentOf(a))
		} else {
			err = h.Recorder.BeginStep(t.Context(), a.Claim, step)
		}

		if err != nil {
			t.Fatalf("%s: begin of step %s = %v", tc.name, step, err)
		}
	}

	if tc.delivered {
		if err := h.Recorder.Delivered(t.Context(), a.Claim, delivered(commitDef, tc.delivery)); err != nil {
			t.Fatalf("%s: Delivered = %v", tc.name, err)
		}
	}
}

// testExpiredPush lets the deliver phase of a direct push that began wait until
// the job expires. The reason tells of the push.
func testExpiredPush(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	writeBack(t, h.Harness, f, f.unit, job.DeliveryDirectPush)
	a := claimOf(t, h.Harness, runnerOne, longRenew, job.KindWriteBack)

	if err := h.Recorder.BeginCommit(t.Context(), a.Claim, intentOf(a)); err != nil {
		t.Fatalf("BeginCommit = %v", err)
	}

	if err := h.Claimer.Postpone(t.Context(), a.Claim, longWait, job.WaitGitHostBudget); err != nil {
		t.Fatalf("Postpone = %v", err)
	}

	runReconcile(t, h.Harness, job.DefaultDispatchTimeout+time.Hour)

	j := jobOf(t, h.Harness, a.Claim.Job)
	if j.State != job.StateExpired || !strings.Contains(j.Reason, job.TrailerJob+": "+string(j.ID)) {
		t.Fatalf("job = %s with the reason %q, want expired and the trailer", j.State, j.Reason)
	}
}

// canceledPush is one job of testCanceledPush. begin tells whether its commit
// began, and end how the executor ended the phase.
type canceledPush struct {
	name     string
	delivery job.Delivery
	begin    bool
	end      pushEnd
	want     bool
}

// pushEnd is how the executor of a canceledPush ends its phase.
type pushEnd string

const (
	pushGivenBack pushEnd = "given back"
	pushPostponed pushEnd = "postponed"
	pushLost      pushEnd = "lost"
	pushFailed    pushEnd = "failed"
	pushDone      pushEnd = "succeeded"
	pushRefused   pushEnd = "refused"
)

// endPush ends the deliver phase of a, whose job is canceling, with end. The claim of a
// lost push must be short already.
func endPush(t *testing.T, h RecorderHarness, a *job.Assignment, end pushEnd) {
	t.Helper()

	var err error

	switch end {
	case pushLost:
		expired(t, a.Claim)

		// One claim ends the canceled phase. A poll until a deadline can return
		// the error of the deadline.
		noWork(t, h.Harness, runnerTwo, job.KindWriteBack, "of a lost push after the cancel")
	case pushGivenBack:
		err = h.Claimer.Release(t.Context(), a.Claim, job.ReleaseGiveBack)
	case pushPostponed:
		err = h.Claimer.Postpone(t.Context(), a.Claim, longWait, job.WaitGitHostBudget)
	case pushRefused:
		err = h.Claimer.Release(t.Context(), a.Claim, job.ReleaseStepUserRefused)
	case pushFailed:
		err = h.Claimer.Finish(
			t.Context(),
			a.Claim,
			job.Outcome{LeaseLost: false, Succeeded: false, Message: "stopped", ResourcesLeft: nil, UnstoredState: nil},
		)
	case pushDone:
		err = h.Claimer.Finish(t.Context(), a.Claim, succeeded())
	default:
		t.Fatalf("the end %q of a push is not known", end)
	}

	if err != nil {
		t.Fatalf("end of a push that is %s = %v", end, err)
	}
}

// cancel runs the job until its cancel ended the phase, and returns it.
func (tc *canceledPush) cancel(t *testing.T, h RecorderHarness, f fixture) job.Job {
	t.Helper()

	unit, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", tc.name)
	if err != nil {
		t.Fatalf("CreateUnit(%s) = %v", tc.name, err)
	}

	writeBack(t, h.Harness, f, unit, tc.delivery)
	a := claimOf(t, h.Harness, runnerOne, longRenew, job.KindWriteBack)

	if tc.begin {
		if err = h.Recorder.BeginCommit(t.Context(), a.Claim, intentOf(a)); err != nil {
			t.Fatalf("%s: BeginCommit = %v", tc.name, err)
		}
	}

	if tc.end == pushLost {
		shorten(t, h.Harness, a)
	}

	cancelJob(t, h.Harness, f, a.Claim.Job)

	endPush(t, h, a, tc.end)

	return jobOf(t, h.Harness, a.Claim.Job)
}

// longestBranch is the number of bytes of the longest branch name that a job takes.
const longestBranch = 255

// testReconcileLostPush checks the end of a canceling write-back job whose operation ended
// with no change of the job. The branch has the longest name that a job takes, so the reason
// is longer than the audit log takes, and the reconcile must cut it.
func testReconcileLostPush(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)

	for _, tc := range []struct {
		name string
		// last is what the executor did last.
		last func(a *job.Assignment) error
		want job.State
	}{
		{"lost-review", func(a *job.Assignment) error {
			return h.Recorder.BeginStep(t.Context(), a.Claim, job.WriteBackStepReview)
		}, job.StateFailed},
		{"lost-delivery", func(a *job.Assignment) error {
			return h.Recorder.Delivered(t.Context(), a.Claim, delivered(commitDef, job.DeliveryReviewRequest))
		}, job.StateAwaitingState},
	} {
		id := lostPush(t, h, f, reviewClaim(t, h, f, tc.name), tc.last)

		if res := runReconcile(t, h.Harness, 0); res.Ended != 1 || res.Failed != 0 {
			t.Fatalf("%s: reconcile = %+v, want one ended job", tc.name, res)
		}

		got := jobOf(t, h.Harness, id)
		if got.State != tc.want || (got.Reason == "") != (tc.want == job.StateAwaitingState) {
			t.Fatalf("%s: job = %s, %q, want %s", tc.name, got.State, got.Reason, tc.want)
		}

		if n := reconcileEntries(t, h.Harness, f, id); n != 1 {
			t.Fatalf("%s: %d audit entries of the reconcile, want 1", tc.name, n)
		}
	}
}

// lostPush begins the commit of the write-back job of a, and runs last. It then cancels the
// job and ends its operation alone.
func lostPush(
	t *testing.T, h RecorderHarness, f fixture, a *job.Assignment, last func(a *job.Assignment) error,
) job.ID {
	t.Helper()

	intent := job.DeliveryIntent{Branch: strings.Repeat("a", longestBranch), Changes: someChanges}

	if err := h.Recorder.BeginCommit(t.Context(), a.Claim, intent); err != nil {
		t.Fatalf("BeginCommit = %v", err)
	}

	if err := last(a); err != nil {
		t.Fatalf("the last act of the executor = %v", err)
	}

	cancelWithReason(t, h.Harness, f, a.Claim.Job)

	if err := h.Durable.Release(t.Context(), a.Claim.Claim); err != nil {
		t.Fatalf("Release of the operation = %v", err)
	}

	return a.Claim.Job
}

// failedCommit returns a write-back job that failed after the begin of its
// commit.
func failedCommit(t *testing.T, h RecorderHarness, f fixture, name string) job.Job {
	t.Helper()

	a := reviewClaim(t, h, f, name)

	if err := h.Recorder.BeginCommit(t.Context(), a.Claim, intentOf(a)); err != nil {
		t.Fatalf("BeginCommit = %v", err)
	}

	stored := jobOf(t, h.Harness, a.Claim.Job)

	return apply(t, h.Harness, f, change(&stored, job.EventPhaseFailed))
}

// cleanupOf returns a cleanup with the state s, and with a reason when s needs
// one.
func cleanupOf(s job.CleanupState) job.Cleanup {
	reason := ""
	if s == job.CleanupKept {
		reason = "a person pushed to the branch"
	}

	return job.Cleanup{State: s, Reason: reason, At: time.Time{}}
}

func testSetCleanup(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	j := failedCommit(t, h, f, "unit-0")

	// Each row writes a state. The job has the state want after it, and the row
	// adds one audit entry only when it changes the job.
	for i, row := range []struct {
		write, want job.CleanupState
		changes     bool
	}{
		{job.CleanupKept, job.CleanupKept, true},
		{job.CleanupKept, job.CleanupKept, false},
		{job.CleanupClosing, job.CleanupClosing, true},
		{job.CleanupClosing, job.CleanupClosing, false},
		{job.CleanupDeleting, job.CleanupDeleting, true},
		{job.CleanupDeleting, job.CleanupDeleting, false},
		{job.CleanupAbsent, job.CleanupDeleting, false},
		{job.CleanupDeleted, job.CleanupDeleted, true},
		{job.CleanupAbsent, job.CleanupDeleted, false},
		{job.CleanupClosing, job.CleanupClosing, true},
		{job.CleanupAbsent, job.CleanupAbsent, true},
	} {
		before, entries := jobOf(t, h.Harness, j.ID), countEntries(t, h, f)
		e := []audit.Entry{entry(j.Spec.Unit, job.ActionJobRead)}

		if err := h.Jobs.SetCleanup(t.Context(), j.ID, cleanupOf(row.write), f.fence, e); err != nil {
			t.Fatalf("row %d: SetCleanup(%s) = %v", i, row.write, err)
		}

		got := jobOf(t, h.Harness, j.ID)
		if got.Cleanup == nil || got.Cleanup.State != row.want || got.Cleanup.At.IsZero() ||
			got.Cleanup.Reason != cleanupOf(row.want).Reason || got.State != job.StateFailed {
			t.Fatalf("row %d: cleanup = %+v of a job %s, want %s with a time", i, got.Cleanup, got.State, row.want)
		}

		added := countEntries(t, h, f) - entries
		if changed := got.Version != before.Version; changed != row.changes || (added == 1) != row.changes {
			t.Fatalf("row %d: changed = %v with %d entries, want a change = %v", i, changed, added, row.changes)
		}
	}
}

func countEntries(t *testing.T, h RecorderHarness, f fixture) int {
	t.Helper()

	return auditCount(t, h.Harness, f)
}

func testSetCleanupInvalid(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	set := func(id job.ID, c job.Cleanup) error {
		return h.Jobs.SetCleanup(t.Context(), id, c, f.fence, nil)
	}

	running := reviewClaim(t, h, f, "unit-0")
	if err := h.Recorder.BeginCommit(t.Context(), running.Claim, intentOf(running)); err != nil {
		t.Fatalf("BeginCommit = %v", err)
	}

	noIntent := claimedWriteBack(t, h.Harness, f, f.unit, job.DeliveryReviewRequest)
	noIntent = apply(t, h.Harness, f, change(&noIntent, job.EventPhaseFailed))

	deliverJob(t, h.Harness, f, "unit-1")
	pushed := claimOf(t, h.Harness, runnerOne, longRenew, job.KindWriteBack)

	if err := h.Recorder.BeginCommit(t.Context(), pushed.Claim, intentOf(pushed)); err != nil {
		t.Fatalf("BeginCommit = %v", err)
	}

	push := jobOf(t, h.Harness, pushed.Claim.Job)
	push = apply(t, h.Harness, f, change(&push, job.EventPhaseFailed))

	for name, id := range map[string]job.ID{
		"a job that runs": running.Claim.Job, "a job with no intent": noIntent.ID, "a direct push": push.ID,
	} {
		if err := set(id, cleanupOf(job.CleanupDeleting)); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("SetCleanup of %s = %v, want ErrInvalid", name, err)
		}

		if got := jobOf(t, h.Harness, id); got.Cleanup != nil {
			t.Errorf("SetCleanup of %s stored %+v", name, got.Cleanup)
		}
	}

	if err := set("job-none", cleanupOf(job.CleanupAbsent)); !errors.Is(err, job.ErrNotFound) {
		t.Errorf("SetCleanup of an unknown job = %v, want ErrNotFound", err)
	}

	failed := failedCommit(t, h, f, "unit-2")

	for name, c := range map[string]job.Cleanup{
		"no state":                       {State: "", Reason: "", At: time.Time{}},
		"an unknown state":               {State: "gone", Reason: "", At: time.Time{}},
		"a branch that stays, no reason": {State: job.CleanupKept, Reason: "", At: time.Time{}},
		"a deleted branch with a reason": {State: job.CleanupDeleted, Reason: "x", At: time.Time{}},
		"a reason with a control code":   {State: job.CleanupKept, Reason: "a\nb", At: time.Time{}},
		"a reason that an entry refuses": {State: job.CleanupKept, Reason: strings.Repeat("a", longReason), At: time.Time{}},
		"a state with other letters":     {State: "Deleted", Reason: "", At: time.Time{}},
	} {
		if err := set(failed.ID, c); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("SetCleanup with %s = %v, want ErrInvalid", name, err)
		}
	}
}

func testSetCleanupFenced(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	j := failedCommit(t, h, f, "unit-0")

	other, err := h.Domain.CreateNamespace(t.Context(), "other")
	if err != nil {
		t.Fatalf("CreateNamespace = %v", err)
	}

	unit, err := h.Domain.CreateUnit(t.Context(), other, "opentofu", "network")
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}

	foreign := []audit.Entry{entry(unit, job.ActionJobRead)}

	err = h.Jobs.SetCleanup(t.Context(), j.ID, cleanupOf(job.CleanupDeleting), f.fence, foreign)
	wantError(t, "SetCleanup with an entry of another namespace", err, audit.ErrInvalidEntry)

	if _, err = h.Domain.BumpFence(t.Context(), f.fence); err != nil {
		t.Fatalf("BumpFence = %v", err)
	}

	err = h.Jobs.SetCleanup(t.Context(), j.ID, cleanupOf(job.CleanupDeleting), f.fence, nil)
	wantError(t, "SetCleanup with a stale fence", err, namespace.ErrFenced)

	if got := jobOf(t, h.Harness, j.ID); got.Cleanup != nil {
		t.Fatalf("a refused SetCleanup stored %+v", got.Cleanup)
	}
}
