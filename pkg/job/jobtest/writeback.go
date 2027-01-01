package jobtest

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// writeBack stores a write-back job of unit with the delivery d.
func writeBack(t *testing.T, h Harness, f fixture, unit identity.Object, d job.Delivery) job.Job {
	t.Helper()

	j := newWriteBack(unit, d)

	return create(t, h, f, j, dispatchOf(j))
}

// newWriteBack returns a queued write-back job of unit with the delivery d.
func newWriteBack(unit identity.Object, d job.Delivery) *job.Job {
	j := newJob(unit, job.OperationApply, "")
	j.Spec.Executor, j.Spec.Steps, j.Spec.Pool, j.Spec.Profiles, j.Spec.Delivery = job.ExecutorWriteBack, nil, "", nil, d
	j.Spec.Edits = []job.FileEdit{{Path: "network.tfvars.json", Keys: map[string][]byte{"size": []byte(`"large"`)}}}
	j.Phases = j.Phases[:1]
	j.Phases[0].Kind = job.PhaseDeliver

	return j
}

// claimedWriteBack stores a write-back job that an instance runs.
func claimedWriteBack(t *testing.T, h Harness, f fixture, unit identity.Object, d job.Delivery) job.Job {
	t.Helper()

	stored := writeBack(t, h, f, unit, d)
	claimOp(t, h, "instance-a", job.KindWriteBack, time.Minute)

	return claimed(t, h, f, &stored, "instance-a")
}

// deliver stores a write-back job of unit with the delivery d that
// delivered and waits for a state version.
func deliver(t *testing.T, h Harness, f fixture, unit identity.Object, d job.Delivery) job.Job {
	t.Helper()

	stored := claimedWriteBack(t, h, f, unit, d)

	branch, review := mainRef, ""
	if d == job.DeliveryReviewRequest {
		branch, review = "dustpan/"+string(stored.ID), "https://forge.example/acme/infra/pull/7"
	}

	done := change(&stored, job.EventDelivered)
	done.Delivery = &job.DeliveryResult{
		Delivery: d, Commit: commitDef, Branch: branch, ReviewRequest: review, MergedAt: time.Time{},
		DeliveredAt: time.Now().UTC(),
	}
	stored = apply(t, h, f, done)

	if stored.State != job.StateAwaitingState || stored.Delivery == nil || stored.Delivery.DeliveredAt.IsZero() {
		t.Fatalf("delivered job = %s, %+v; want awaiting-state with a delivery time", stored.State,
			stored.Delivery)
	}

	return stored
}

// followUp reports whether the operation of kind k of the job id exists:
// a start with its key returns it and created false.
func followUp(t *testing.T, h Harness, id job.ID, k durable.Kind) bool {
	t.Helper()

	key := job.FollowUpKey(id, k)

	switch k {
	case job.KindAbandon:
		key = job.AbandonKey(id, jobOf(t, h, id).StateChangedAt)
	case job.KindVerify:
		key = job.VerifyKey(id, jobOf(t, h, id).StateChangedAt)
	default:
	}

	_, created, err := h.Durable.Start(t.Context(), durable.StartRequest{
		Key: key, Kind: k, Version: 1, Input: nil,
	})
	if err != nil {
		t.Fatalf("durable Start(%s) = %v", k, err)
	}

	return !created
}

func testCancelAwaitingState(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := deliver(t, h, f, f.unit, job.DeliveryReviewRequest)

	got := apply(t, h, f, change(&j, job.EventCancel))
	if got.State != job.StateCanceled {
		t.Fatalf("cancel in awaiting-state = %s, want canceled", got.State)
	}

	if !followUp(t, h, j.ID, job.KindAbandon) {
		t.Fatalf("cancel in awaiting-state started no %s operation", job.KindAbandon)
	}
}

// testEndWithoutDelivery ends write-back jobs that recorded no delivery. The
// executor can have made the branch before it stopped, so a job with a review
// request that an instance claimed starts an abandon.
func testEndWithoutDelivery(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	failed := claimedWriteBack(t, h, f, f.unit, job.DeliveryReviewRequest)
	failed = apply(t, h, f, change(&failed, job.EventPhaseFailed))

	canceled := claimedWriteBack(t, h, f, f.unit, job.DeliveryReviewRequest)
	canceled = apply(t, h, f, change(&canceled, job.EventCancel))

	if canceled.State != job.StateCanceling || !followUp(t, h, failed.ID, job.KindAbandon) {
		t.Fatalf("canceled job = %s, want canceling; the failed job must start %s", canceled.State, job.KindAbandon)
	}

	canceled = apply(t, h, f, change(&canceled, job.EventRelease))
	if canceled.State != job.StateCanceled || !followUp(t, h, canceled.ID, job.KindAbandon) {
		t.Fatalf("released job = %s, want canceled with %s", canceled.State, job.KindAbandon)
	}

	pushed := claimedWriteBack(t, h, f, f.unit, job.DeliveryDirectPush)
	pushed = apply(t, h, f, change(&pushed, job.EventPhaseFailed))

	if followUp(t, h, pushed.ID, job.KindAbandon) {
		t.Fatalf("a failed direct push started %s, want none", job.KindAbandon)
	}
}

func testObserveStaleFence(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := deliver(t, h, f, f.unit, job.DeliveryDirectPush)

	if _, err := h.Domain.BumpFence(t.Context(), f.fence); err != nil {
		t.Fatalf("BumpFence = %v", err)
	}

	if h.WriteState == nil {
		t.Fatal("the harness gives no state writer")
	}

	_, err := h.WriteState(t.Context(), f.fence, f.unit, true)
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("WriteState with a stale fence = %v, want ErrFenced", err)
	}

	assertState(t, h, j.ID, job.StateAwaitingState)
}

func testFinalStateVersionCloses(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	other, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", "dns")
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}

	delivered := deliver(t, h, f, f.unit, job.DeliveryDirectPush)

	// No state version closed the job, so it has nothing to verify.
	err = h.Jobs.SetVerification(t.Context(), delivered.ID, verifiedBy(job.RuleContent), f.fence, nil)
	wantError(t, "SetVerification of an open job", err, job.ErrInvalid)

	// A final write of another unit closes none of this unit.
	writeStateOf(t, h, f.fence, other, true)
	assertState(t, h, delivered.ID, job.StateAwaitingState)

	elsewhere := deliver(t, h, f, other, job.DeliveryDirectPush)

	// An intermediate write of the unit closes none of its jobs.
	writeState(t, h, f, false)
	assertState(t, h, delivered.ID, job.StateAwaitingState)

	closedBy := writeState(t, h, f, true)

	closed, err := h.Jobs.Get(t.Context(), delivered.ID)
	if err != nil || closed.State != job.StateSucceeded || closed.Closed == nil ||
		closed.Closed.VersionID != closedBy || closed.Verification != job.VerificationPending {
		t.Fatalf("closed job = %s, %+v, %q, %v; want succeeded, closed by %s, verification pending",
			closed.State, closed.Closed, closed.Verification, err, closedBy)
	}

	if !followUp(t, h, delivered.ID, job.KindVerify) {
		t.Fatalf("the close started no %s operation", job.KindVerify)
	}

	assertState(t, h, elsewhere.ID, job.StateAwaitingState)
}

func testMergeAndVerify(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := deliver(t, h, f, f.unit, job.DeliveryReviewRequest)

	if !followUp(t, h, j.ID, job.KindReviewWatch) {
		t.Fatalf("the delivery of a review request started no %s operation", job.KindReviewWatch)
	}

	// The final version is written before the merge. The merge at its time
	// closes the job on it.
	closedBy := writeState(t, h, f, true)
	if fv := finalVersionOf(t, h, f.fence.Namespace, f.unit.UnitID()); fv.VersionID != closedBy {
		t.Fatalf("final version = %s, want the write %s", fv.VersionID, closedBy)
	}

	merged := change(&j, job.EventMerged)
	merged.MergedAt = finalVersionOf(t, h, f.fence.Namespace, f.unit.UnitID()).At
	j = apply(t, h, f, merged)

	if j.State != job.StateSucceeded || j.Closed == nil || j.Closed.VersionID != closedBy {
		t.Fatalf("merged job = %s, %+v; want succeeded, closed by %s", j.State, j.Closed, closedBy)
	}

	refuseResults(t, h, f, j.ID)
}

// testPendingHoldsNothing proves that a job that waits for its verification for ever stops
// nobody: it ended, so a cancel is refused, and the next job of the unit runs to its end.
func testPendingHoldsNothing(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := deliver(t, h, f, f.unit, job.DeliveryDirectPush)
	writeState(t, h, f, true)

	got := jobOf(t, h, j.ID)
	if got.State != job.StateSucceeded || got.Verification != job.VerificationPending {
		t.Fatalf("closed job = %s, %q; want succeeded, pending", got.State, got.Verification)
	}

	_, err := h.Jobs.Apply(t.Context(), change(&got, job.EventCancel), f.fence, nil)
	wantError(t, "cancel of a job that ended", err, job.ErrFinished)

	next := deliver(t, h, f, f.unit, job.DeliveryDirectPush)
	writeState(t, h, f, true)
	assertState(t, h, next.ID, job.StateSucceeded)
}

// testSetVerification stores each kind of result, each for a job of its own.
func testSetVerification(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for i, r := range []job.VerificationResult{
		notVerified(job.VerificationUnknown, "the Git host did not answer"),
		notVerified(job.VerificationUnverified, "the state names no commit"),
		verifiedBy(job.RuleDeliveredCommit),
		verifiedBy(job.RuleMergeCommit),
		verifiedBy(job.RuleContent),
	} {
		unit, err := h.Domain.CreateUnit(t.Context(), f.fence, "opentofu", "verify-"+strconv.Itoa(i))
		if err != nil {
			t.Fatalf("CreateUnit = %v", err)
		}

		j := deliver(t, h, f, unit, job.DeliveryDirectPush)
		writeStateOf(t, h, f.fence, unit, true)
		wantVerification(t, h, f, j.ID, r)

		// A worker that is late cannot replace the result.
		late := notVerified(job.VerificationUnknown, "a late worker")
		err = h.Jobs.SetVerification(t.Context(), j.ID, late, f.fence, nil)
		wantError(t, "SetVerification of a job with a result", err, job.ErrConflict)
	}
}

// testSetVerificationNoAudit proves that a result with no audit entry is not stored.
func testSetVerificationNoAudit(t *testing.T, h Harness) {
	t.Helper()

	if h.FailAudit == nil {
		t.Skip("the harness cannot make the audit append fail")
	}

	f := setUp(t, h)
	j := deliver(t, h, f, f.unit, job.DeliveryDirectPush)
	writeState(t, h, f, true)
	h.FailAudit(t)

	e := []audit.Entry{entry(f.unit, job.ActionJobRead)}
	if err := h.Jobs.SetVerification(t.Context(), j.ID, verifiedBy(job.RuleContent), f.fence, e); err == nil {
		t.Fatal("SetVerification with no audit log = nil, want an error")
	}

	if got := jobOf(t, h, j.ID); got.Verification != job.VerificationPending || got.VerificationNote != nil {
		t.Fatalf("verification = %q, %+v; want pending", got.Verification, got.VerificationNote)
	}
}

// verifiedBy is the result of a verified job.
func verifiedBy(rule job.VerificationRule) job.VerificationResult {
	return job.VerificationResult{
		State: job.VerificationVerified, Note: job.VerificationNote{Rule: rule, Reason: ""},
	}
}

// notVerified is a result with no rule.
func notVerified(state job.Verification, reason string) job.VerificationResult {
	return job.VerificationResult{State: state, Note: job.VerificationNote{Rule: "", Reason: reason}}
}

// refuseResults checks that the closed job id takes no result that is not possible.
func refuseResults(t *testing.T, h Harness, f fixture, id job.ID) {
	t.Helper()

	for _, r := range []job.VerificationResult{
		notVerified(job.VerificationPending, ""),
		notVerified(job.VerificationNone, ""),
		verifiedBy(""),
		verifiedBy("guess"),
		notVerified(job.VerificationUnverified, ""),
	} {
		if err := h.Jobs.SetVerification(t.Context(), id, r, f.fence, nil); !errors.Is(err, job.ErrInvalid) {
			t.Fatalf("SetVerification(%+v) = %v, want ErrInvalid", r, err)
		}
	}
}

// wantVerification sets r two times. The second call changes nothing and adds no audit
// entry.
func wantVerification(t *testing.T, h Harness, f fixture, id job.ID, r job.VerificationResult) {
	t.Helper()

	var version int64

	before := auditCount(t, h, f)

	for i := range 2 {
		e := []audit.Entry{entry(jobOf(t, h, id).Spec.Unit, job.ActionJobRead)}
		if err := h.Jobs.SetVerification(t.Context(), id, r, f.fence, e); err != nil {
			t.Fatalf("SetVerification(%+v) = %v", r, err)
		}

		got, err := h.Jobs.Get(t.Context(), id)
		if err != nil || got.Verification != r.State || got.VerificationNote == nil ||
			*got.VerificationNote != r.Note {
			t.Fatalf("Get = %q, %+v, %v; want %+v", got.Verification, got.VerificationNote, err, r)
		}

		if i == 1 && got.Version != version {
			t.Fatalf("the second write of %+v changed the job from version %d to %d", r, version, got.Version)
		}

		if added := auditCount(t, h, f) - before; added != 1 {
			t.Fatalf("%d audit entries after write %d of %+v, want 1", added, i+1, r)
		}

		version = got.Version
	}
}

// planSize is the size of the plan parts of the stale plan case.
const planSize = 2

// planned stores an apply job whose plan phase made plans that read the
// state version sv at made, and that waits to dispatch its apply phase. The
// gates allowed the plan.
func planned(t *testing.T, h Harness, f fixture, sv string, made time.Time) job.Job {
	t.Helper()

	return create(t, h, f, plannedAt(f.unit, job.OperationApply, sv, made), nil)
}

// plannedAt returns a new job of op on unit at its apply phase, with the plan that its
// plan phase stored at the time made on the state version sv, and that the gates allowed.
func plannedAt(unit identity.Object, op job.Operation, sv string, made time.Time) *job.Job {
	j := newJob(unit, op, "")
	j.Current = 1
	j.Phases[0].StateVersion = sv
	j.Phases[0].Plan = &job.PlanRef{
		ID: "pln-" + string(j.ID), ItemKey: secret.NewItemKeyID(), StateVersion: sv,
		Parts: []job.PlanPart{
			{Kind: job.OutputPlanDisplay, Size: planSize, SHA256: "d1", Secret: false, StoredSize: 0, StoredMD5: ""},
			{Kind: job.OutputPlanApply, Size: planSize, SHA256: "a1", Secret: true, StoredSize: 0, StoredMD5: ""},
		},
		CreatedAt: made, ExpiresAt: history.ExpiresAt(made, history.DefaultRetention), RedactedAt: time.Time{},
	}

	d := decisionFor(j, gate.ResultAllow)
	j.Phases[1].Decision = &d

	return j
}

func testPlanStale(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	old := writeState(t, h, f, false)
	current := writeState(t, h, f, false)
	now := time.Now()

	tests := []struct {
		name string
		sv   string
		made time.Time
		want error
	}{
		{"another state version", old, now, job.ErrPlanStale},
		{"too old", current, now.Add(-job.DefaultMaxPlanAge - time.Hour), job.ErrPlanStale},
		{"fresh", current, now, nil},
	}

	for _, tt := range tests {
		j := planned(t, h, f, tt.sv, tt.made)
		c := dispatch(&j)
		c.PlanNotBefore = now.Add(-job.DefaultMaxPlanAge)

		got, err := h.Jobs.Apply(t.Context(), c, f.fence, nil)
		if tt.want == nil {
			if err != nil || got.State != job.StateDispatched {
				t.Fatalf("%s: dispatch = %s, %v; want dispatched", tt.name, got.State, err)
			}

			continue
		}

		if !errors.Is(err, tt.want) {
			t.Fatalf("%s: dispatch = %v, want %v", tt.name, err, tt.want)
		}

		back := apply(t, h, f, change(&j, job.EventReplan))
		if back.State != job.StateQueued || back.Current != 0 || back.Phases[0].Plan != nil {
			t.Fatalf("%s: replan = %s, phase %d, plan %+v; want queued at the plan phase with no plan",
				tt.name, back.State, back.Current, back.Phases[0].Plan)
		}

		apply(t, h, f, change(&back, job.EventCancel))
	}
}
