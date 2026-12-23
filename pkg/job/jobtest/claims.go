package jobtest

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// claimCases returns the cases of the apply claims of a job. They run only
// for a harness whose database also keeps the claims (Harness.Claims).
func claimCases() []suiteCase {
	return []suiteCase{
		{"a cancel of a queued job ends its claims in the same transaction", testClaimsEndOnCancel},
		{"the cancel of a damaged job ends its claims", testClaimsEndOnDamagedCancel},
		{"a job that rejects ends its claims, and a job that goes on keeps them", testClaimsEndOnFail},
		{"block: a dispatched job ends blocked with an audit entry and no operation", testBlockDispatched},
		{"block: a running job ends blocked with an audit entry and a stopped operation", testBlockRunning},
		{"block: a blocked job stays as it is and no error", testBlockIdempotent},
		{"block: a queued job is refused and stays queued", testBlockQueuedRefused},
	}
}

// The blocking claim and the address of the cases of Block.
const (
	blockedBy = "clm-1"
	blockedAt = "aws_instance.a"
	// claimBase is the base of a claim that no case compares with a state version.
	claimBase = "sv-1"
)

// blockJob calls Block of the claimer of the harness for the job id with the
// blocking claim by and the address blockedAt. It fails the case when the
// claimer of the harness has no Block: a skip would hide the missing method.
func blockJob(t *testing.T, h Harness, f fixture, id job.ID, by string) error {
	t.Helper()

	b, ok := h.Claimer.(job.Blocker)
	if !ok {
		t.Fatalf("the claimer of the harness (%T) does not implement job.Blocker: add Block to it", h.Claimer)
	}

	return b.Block(t.Context(), id, by, blockedAt, f.fence)
}

// wantBlocked fails t unless the job id is blocked with the reason of the
// block, and the audit log holds one denied runner:claim entry of the server
// for the job with that reason.
func wantBlocked(t *testing.T, h Harness, f fixture, id job.ID) job.Job {
	t.Helper()

	got := jobOf(t, h, id)
	if got.State != job.StateBlocked || got.Reason != job.BlockReason(blockedBy, blockedAt) {
		t.Fatalf("job %s = %s with reason %q, want blocked with reason %q",
			id, got.State, got.Reason, job.BlockReason(blockedBy, blockedAt))
	}

	entries, err := h.Domain.AuditEntries(t.Context(), f.fence.Namespace)
	if err != nil {
		t.Fatalf("AuditEntries: %v", err)
	}

	n := 0

	for i := range entries {
		e := &entries[i]
		if e.Action == string(job.ActionRunnerClaim) && e.Outcome == audit.OutcomeDenied && e.JobID == string(id) {
			n++

			if e.Subject != "@server" || e.Reason != got.Reason {
				t.Fatalf("audit entry of the block = %+v, want the subject @server and the reason %q", *e, got.Reason)
			}
		}
	}

	if n != 1 {
		t.Fatalf("job %s has %d denied claim entries, want 1", id, n)
	}

	return got
}

func testBlockDispatched(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := newJob(f.unit, job.OperationRefresh, "")
	stored := create(t, h, f, j, dispatchOf(j))

	if err := blockJob(t, h, f, stored.ID, blockedBy); err != nil {
		t.Fatalf("Block of a dispatched job = %v", err)
	}

	wantBlocked(t, h, f, stored.ID)

	// The operation of the phase ended. No runner can claim it.
	op, err := h.Durable.Get(t.Context(), durable.ID(stored.Phases[stored.Current].Operation))
	if err != nil || op.State != durable.StateCanceled {
		t.Fatalf("operation after the block = %s, %v; want canceled", op.State, err)
	}

	_, err = h.Claimer.Claim(t.Context(), request("runner-1", time.Minute, runnerKind(&stored)))
	if !errors.Is(err, durable.ErrNoWork) {
		t.Fatalf("Claim after the block = %v, want ErrNoWork", err)
	}
}

func testBlockRunning(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := newJob(f.unit, job.OperationRefresh, "")
	stored := create(t, h, f, j, dispatchOf(j))
	a := claim(t, h, "runner-1", time.Minute, runnerKind(&stored))
	assertState(t, h, stored.ID, job.StateRunning)

	if err := blockJob(t, h, f, stored.ID, blockedBy); err != nil {
		t.Fatalf("Block of a running job = %v", err)
	}

	wantBlocked(t, h, f, stored.ID)

	// The cancel of the operation stops the holder at its next write.
	op, err := h.Durable.Get(t.Context(), a.Claim.Claim.Operation)
	if err != nil || (!op.State.Terminal() && !op.CancelRequested) {
		t.Fatalf("operation after the block = %+v, %v; want a stopped operation", op, err)
	}

	// The job is terminal, so the holder cannot end the phase.
	if err := h.Claimer.Release(t.Context(), a.Claim, job.ReleaseGiveBack); err == nil {
		t.Fatal("Release of the phase of a blocked job succeeded, want an error")
	}

	assertState(t, h, stored.ID, job.StateBlocked)
}

func testBlockIdempotent(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := newJob(f.unit, job.OperationRefresh, "")
	stored := create(t, h, f, j, dispatchOf(j))

	if err := blockJob(t, h, f, stored.ID, blockedBy); err != nil {
		t.Fatalf("first Block = %v", err)
	}

	first := jobOf(t, h, stored.ID)

	if err := blockJob(t, h, f, stored.ID, "clm-2"); err != nil {
		t.Fatalf("second Block = %v, want nil", err)
	}

	again := wantBlocked(t, h, f, stored.ID)
	if again.Version != first.Version {
		t.Fatalf("version after the second Block = %d, want %d", again.Version, first.Version)
	}
}

func testBlockQueuedRefused(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	stored := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)

	if err := blockJob(t, h, f, stored.ID, blockedBy); !errors.Is(err, job.ErrTransition) {
		t.Fatalf("Block of a queued job = %v, want ErrTransition", err)
	}

	assertState(t, h, stored.ID, job.StateQueued)
}

// registerJobClaim stores one accepted claim of jobID on the workspace of
// the unit, and returns its ID. The claims of other jobs stay as they are.
func registerJobClaim(t *testing.T, h Harness, f fixture, jobID job.ID, address string) string {
	t.Helper()

	wsID := workspace.ID(f.unit.UnitID())
	id := "clm-" + string(jobID)
	claim := workspace.Claim{
		ID:             id,
		WorkspaceID:    wsID,
		Base:           "sv-1",
		NoState:        false,
		Addresses:      []string{address},
		Principal:      "al",
		JobID:          string(jobID),
		Trigger:        "",
		State:          workspace.ClaimAccepted,
		StartedAt:      time.Now().UTC().Truncate(time.Millisecond),
		EndedAt:        time.Time{},
		LeaseEndsAt:    time.Time{},
		RenewedAt:      time.Time{},
		BlockerID:      "",
		OverlapAddress: "",
		StrictCase:     workspace.StrictNone,
		RefusalCase:    workspace.StrictNone,
		PlanID:         "pln-1",
	}
	e := entry(f.unit, identity.ActionUnitClaimRegister)
	e.ObjectID = id

	err := h.Claims.WithClaims(t.Context(), wsID, f.fence, func(tx workspace.ClaimTx) error {
		return tx.Insert(t.Context(), claim, e)
	})
	if err != nil {
		t.Fatalf("register the claim of %s: %v", jobID, err)
	}

	return id
}

// claimState returns the state of the claim id on the workspace of the unit.
func claimState(t *testing.T, h Harness, f fixture, id string) workspace.Claim {
	t.Helper()

	list, err := h.Claims.ListClaims(t.Context(), workspace.ID(f.unit.UnitID()))
	if err != nil {
		t.Fatalf("ListClaims: %v", err)
	}

	var got workspace.Claim

	found := false

	for i := range list {
		if list[i].ID == id {
			got, found = list[i], true
		}
	}

	if !found {
		t.Fatalf("claim %s is not in the list %+v", id, list)
	}

	return got
}

// wantClaimEnded fails t unless the claim id is ended with an end time and
// the audit log holds one entry of its end, by the server, that names the
// claim, the job and the unit of f.
func wantClaimEnded(t *testing.T, h Harness, f fixture, id string, jobID job.ID) {
	t.Helper()

	got := claimState(t, h, f, id)
	if got.State != workspace.ClaimEnded || got.EndedAt.IsZero() {
		t.Fatalf("claim %s = %+v, want an ended claim with an end time", id, got)
	}

	entries, err := h.Domain.AuditEntries(t.Context(), f.fence.Namespace)
	if err != nil {
		t.Fatalf("AuditEntries: %v", err)
	}

	var ends []audit.Entry

	for i := range entries {
		e := &entries[i]
		if e.ObjectID == id && e.Subject == "@server" && strings.HasPrefix(e.Reason, "claim ended: ") {
			ends = append(ends, entries[i])
		}
	}

	if len(ends) != 1 || ends[0].JobID != string(jobID) || ends[0].Object != f.unit.String() {
		t.Fatalf("entries of the end of claim %s = %+v, want one entry by @server with the job and the unit", id, ends)
	}
}

// wantClaimAccepted fails t unless the claim id is accepted.
func wantClaimAccepted(t *testing.T, h Harness, f fixture, id string) {
	t.Helper()

	if got := claimState(t, h, f, id); got.State != workspace.ClaimAccepted || !got.EndedAt.IsZero() {
		t.Fatalf("claim %s = %+v, want an accepted claim", id, got)
	}
}

func testClaimsEndOnCancel(t *testing.T, h Harness) {
	t.Helper()

	if h.Claims == nil {
		t.Skip("the harness keeps no claims")
	}

	f := setUp(t, h)
	mine := create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)
	other := create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)
	mineClaim := registerJobClaim(t, h, f, mine.ID, "aws_instance.a")
	otherClaim := registerJobClaim(t, h, f, other.ID, "aws_instance.b")

	apply(t, h, f, change(&mine, job.EventCancel))

	wantClaimEnded(t, h, f, mineClaim, mine.ID)
	wantClaimAccepted(t, h, f, otherClaim)
}

func testClaimsEndOnDamagedCancel(t *testing.T, h Harness) {
	t.Helper()

	if h.Claims == nil {
		t.Skip("the harness keeps no claims")
	}

	f := setUp(t, h)
	j := create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)
	claim := registerJobClaim(t, h, f, j.ID, "aws_instance.a")

	if err := h.Domain.DamageJobBody(t.Context(), j.ID); err != nil {
		t.Fatalf("DamageJobBody: %v", err)
	}

	cancelEntry := []audit.Entry{entry(f.unit, job.ActionJobCancel)}

	if _, err := h.Jobs.CancelDamaged(t.Context(), j.ID, f.fence, cancelEntry); err != nil {
		t.Fatalf("CancelDamaged: %v", err)
	}

	wantClaimEnded(t, h, f, claim, j.ID)
}

func testClaimsEndOnFail(t *testing.T, h Harness) {
	t.Helper()

	if h.Claims == nil {
		t.Skip("the harness keeps no claims")
	}

	f := setUp(t, h)
	j := create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)
	claim := registerJobClaim(t, h, f, j.ID, "aws_instance.a")

	// A change that keeps the job open keeps its claims.
	waiting := apply(t, h, f, change(&j, job.EventNeedApproval))
	if waiting.State.Terminal() {
		t.Fatalf("job after need-approval is %s, want an open state", waiting.State)
	}

	wantClaimAccepted(t, h, f, claim)

	// A terminal event of another kind than a cancel ends them too.
	rejected := change(&waiting, job.EventRejected)
	rejected.Reason = "rejected"

	if got := apply(t, h, f, rejected); !got.State.Terminal() {
		t.Fatalf("job after rejected is %s, want a terminal state", got.State)
	}

	wantClaimEnded(t, h, f, claim, j.ID)
}
