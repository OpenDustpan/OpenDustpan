package storetest

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// ClaimFinalizeStore is every port that the claim finalize suite exercises:
// the workspace ports and the claim port of one database, so that the
// finalize can read the claim in its own transaction.
type ClaimFinalizeStore interface {
	WorkspaceStore
	workspace.ClaimStore
}

// ClaimLeaseForcer is an optional capability of the claim finalize store. A
// claim of a job never has a lease: validation and a table check refuse it.
// ForceClaimLease writes a lease end on such a claim anyway, as a damaged row
// from another version would have it, so that the lease clause of the claim
// lookup has its own test. An adapter implements it with SQL that skips the
// table check, on the throwaway store of the test only.
type ClaimLeaseForcer interface {
	// ForceClaimLease sets the lease end of the claim to endsAt.
	ForceClaimLease(ctx context.Context, claimID string, endsAt time.Time) error
}

// VersionClaimForcer is an optional capability of the claim finalize store.
// ForceVersionClaim writes a claim ID on a version row, as a damaged row from
// another version would have it, so that the check of the row count of the
// claim write has its own test. An adapter implements it with SQL, on the
// throwaway store of the test only.
type VersionClaimForcer interface {
	// ForceVersionClaim sets the claim ID of the version id to claimID.
	ForceVersionClaim(ctx context.Context, id workspace.StateVersionID, claimID string) error
}

// ClaimFinalizeReopener is an optional capability of the claim finalize store.
// Reopen opens its database again, as a server that starts again does. An
// adapter that keeps its rows only in memory does not implement it.
type ClaimFinalizeReopener interface {
	// Reopen replaces the open store of the receiver with a new one on the
	// same database. The adapter closes the new store with t.Cleanup.
	Reopen(t *testing.T)
}

// ClaimFinalizeFactory returns a fresh, empty store for one subtest.
type ClaimFinalizeFactory func(t *testing.T) ClaimFinalizeStore

// claimFinalizeCase is one case of the claim finalize suite.
type claimFinalizeCase struct {
	test func(t *testing.T, s ClaimFinalizeStore)
	name string
}

// RunClaimFinalize executes the conformance suite of
// workspace.StateStore.FinalizeStateVersionForClaim against stores produced
// by newStore.
func RunClaimFinalize(t *testing.T, newStore ClaimFinalizeFactory) {
	t.Helper()

	cases := []claimFinalizeCase{
		{name: "a finalize under the live claim of the origin job commits", test: testClaimFinalizeLive},
		{
			name: "a finalize under the claim of a whole workspace with no state commits the first version",
			test: testClaimFinalizeFirstVersion,
		},
		{
			name: "a finalize under an ended claim is ErrClaimEnded and writes nothing",
			test: testClaimFinalizeEnded,
		},
		{
			name: "a finalize under a claim of another job or workspace, or no claim, is ErrClaimEnded",
			test: testClaimFinalizeNotTheClaim,
		},
		{
			name: "a finalize under a claim whose lease ended or ends now is ErrClaimEnded; a later lease commits",
			test: testClaimFinalizeLease,
		},
		{
			name: "a finalize of a version with no origin job under a claim with no job is ErrClaimEnded",
			test: testClaimFinalizeWrapperClaim,
		},
		{
			name: "a finalize under a live claim keeps the fence and the expected current version checks",
			test: testClaimFinalizeKeepsChecks,
		},
		{
			name: "a finalize with no claim during a strict claim is ErrWholeUnitLocked and writes nothing",
			test: testClaimFinalizeDuringStrict,
		},
		{
			name: "a finalize with no claim of the job of the strict claim commits",
			test: testClaimFinalizeOwnStrict,
		},
		{
			name: "a restore during a strict claim is ErrWholeUnitLocked and writes nothing",
			test: testRestoreDuringStrict,
		},
		{
			name: "a finalize of an unsealed version is ErrSealedContent and writes nothing",
			test: testClaimFinalizeUnsealed,
		},
		{
			name: "a finalize whose merge record has no time writes nothing",
			test: testClaimFinalizeIncompleteRecord,
		},
		{
			name: "a finalize whose version row already holds a claim is ErrConcurrentModification",
			test: testClaimFinalizeClaimRowTaken,
		},
		{
			name: "the last version of a claim is the one that the claim committed last, with its attempt",
			test: testLatestVersionOfClaim,
		},
		{
			name: "the touch commits with its version, at the finalize time that the store stamped",
			test: testClaimFinalizeTouch,
		},
		{
			name: "a touch that the store cannot write leaves the version pending",
			test: testClaimFinalizeTouchRefused,
		},
		{
			name: "a client serial that is not higher than the last one of the claim is refused and writes nothing",
			test: testClaimSerialReplay,
		},
		{
			name: "the first client serial of each claim follows its base, not the current version",
			test: testClaimSerialFirstUpload,
		},
		{
			name: "a first upload whose base is not a finalized version of the workspace is ErrBaseSuperseded",
			test: testClaimSerialNoBase,
		},
		{
			name: "a forced version skips the client serial check and sets the last client serial",
			test: testClaimSerialForced,
		},
		{
			name: "a direct write of the job of a strict claim counts as its last client serial",
			test: testClaimSerialDirectWrite,
		},
		{
			name: "of two parallel finalizes with one client serial under one claim, one commits",
			test: testClaimSerialParallel,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newStore(t))
		})
	}
}

// claimFinalizeWorld is a locked workspace with the finalized version base of
// serial 1, a pending version of serial 2 that the job job-a declared, and the
// accepted claim of job-a on that base. The forced-write switches are on.
type claimFinalizeWorld struct {
	base    workspace.StateVersion
	ns      namespace.Namespace
	ws      workspace.Workspace
	other   workspace.Workspace
	version workspace.StateVersion
	claimID string
}

// newClaimFinalizeWorld seeds a claimFinalizeWorld in s.
func newClaimFinalizeWorld(t *testing.T, s ClaimFinalizeStore) claimFinalizeWorld {
	t.Helper()

	ns := newWorkspaceNamespace(t, s, "acme")
	w := turnOnSwitches(t, s, ns, createTestWorkspace(t, s, ns, "network"),
		namespace.Overrides{Forced: true, Unlocked: false})
	other := createTestWorkspace(t, s, ns, "storage")
	locked := lockTestWorkspace(t, s, ns, w, "alice")

	first := createPendingVersion(t, s, ns, newPendingVersion(
		t, locked, locked.Lock.ID, stateInput("lin-1", "v0", 1),
	))
	base := finalizedVersion(first, now().Add(time.Minute), "v0")

	if err := finalizeRecorded(t, s, ns.Fence(), base); err != nil {
		t.Fatalf("finalize the base: %v", err)
	}

	in := newPendingVersion(t, locked, locked.Lock.ID, stateInput("lin-1", "v1", 2))
	in.Origin = identity.StateOrigin{Job: "job-a", Commit: ""}
	pending := createPendingVersion(t, s, ns, in)

	insertJobClaim(
		t,
		s,
		ns.Fence(),
		w.ID,
		jobClaim{id: "clm-a", job: "job-a", base: base.ID, lease: time.Time{}, strict: workspace.StrictNone},
	)

	return claimFinalizeWorld{
		base: base, ns: ns, ws: locked, other: other,
		version: finalizedVersion(pending, now().Add(time.Hour), "v1"), claimID: "clm-a",
	}
}

// claimAt returns the claim finalize of id that expects the base as the
// current version.
func (w *claimFinalizeWorld) claimAt(id string) workspace.ClaimFinalize {
	return workspace.ClaimFinalize{
		Expect:       w.base.ID,
		ClaimID:      id,
		Now:          now().Add(time.Hour),
		Addresses:    nil,
		AllAddresses: false,
	}
}

// assertNothingWritten fails t unless version id is still pending and the base
// is still the current version.
func (w *claimFinalizeWorld) assertNothingWritten(t *testing.T, s ClaimFinalizeStore, id workspace.StateVersionID) {
	t.Helper()

	w.assertPendingAndCurrent(t, s, id, w.base.ID)
}

// assertPendingAndCurrent fails t unless version id is still pending and
// current is the current version.
func (w *claimFinalizeWorld) assertPendingAndCurrent(
	t *testing.T, s ClaimFinalizeStore, id, current workspace.StateVersionID,
) {
	t.Helper()

	stored, err := s.GetStateVersion(t.Context(), id)
	if err != nil || stored.Status != workspace.StatusPending {
		t.Fatalf("version after the refusal: status %v, err %v; want pending", stored.Status, err)
	}

	got, err := s.CurrentStateVersion(t.Context(), w.ws.ID)
	if err != nil || got.ID != current {
		t.Fatalf("current state after the refusal = %s, %v; want %s", got.ID, err, current)
	}
}

// jobClaim names a claim, the job that holds it and its lease end. A zero
// lease means that the claim has no lease.
type jobClaim struct {
	lease time.Time
	id    string
	job   string
	// base is the base version of the claim.
	base   workspace.StateVersionID
	strict workspace.StrictCase
}

// insertJobClaim stores the accepted claim jc on the workspace ws.
func insertJobClaim(t *testing.T, s ClaimFinalizeStore, fence namespace.Fence, ws workspace.ID, jc jobClaim) {
	t.Helper()

	ctx := t.Context()
	id, job := jc.id, jc.job
	planID := ""
	if job != "" {
		planID = "pln-1"
	}

	claim := workspace.Claim{
		ID: id, WorkspaceID: ws, Base: jc.base, Addresses: []string{"null_resource.a"}, Principal: "alice",
		JobID: job, Trigger: "", State: workspace.ClaimAccepted, BlockerID: "", OverlapAddress: "",
		StrictCase: jc.strict, RefusalCase: workspace.StrictNone, PlanID: planID,
		StartedAt: now(), EndedAt: time.Time{}, LeaseEndsAt: jc.lease, RenewedAt: time.Time{}, LastClientSerial: nil,
		NoState: false,
	}

	if jc.strict == workspace.StrictWholeWorkspace {
		claim.Base, claim.NoState, claim.Addresses = "", true, []string{}
	}

	err := s.WithClaims(ctx, ws, fence, func(tx workspace.ClaimTx) error {
		return tx.Insert(ctx, claim, workspacetest.AcceptEntry(fence))
	})
	if err != nil {
		t.Fatalf("insert claim %s of %s: %v", id, job, err)
	}
}

// finalizeForClaim records the attempt key of sv and finalizes it under the
// claim, returning the error of either step.
func finalizeForClaim(
	t *testing.T, s ClaimFinalizeStore, fence namespace.Fence, sv workspace.StateVersion, c workspace.ClaimFinalize,
) error {
	t.Helper()

	if _, err := s.RecordUploadAttempt(t.Context(), sv.ID, sv.Content, fence); err != nil {
		return err
	}

	return s.FinalizeStateVersionForClaim(t.Context(), sv, fence, c)
}

// testClaimFinalizeLive proves a finalize under the live claim of the job
// that declared the version commits the version.
func testClaimFinalizeLive(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	w := newClaimFinalizeWorld(t, s)

	if err := finalizeForClaim(t, s, w.ns.Fence(), w.version, w.claimAt(w.claimID)); err != nil {
		t.Fatalf("finalize under the live claim: %v", err)
	}

	current, err := s.CurrentStateVersion(t.Context(), w.ws.ID)
	if err != nil {
		t.Fatalf("current state: %v", err)
	}

	if current.ID != w.version.ID {
		t.Fatalf("current = %s, want %s", current.ID, w.version.ID)
	}
}

// testClaimFinalizeFirstVersion proves that the first version of a workspace commits
// under a claim that records that there was no state. The merge record then has no base.
func testClaimFinalizeFirstVersion(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	ctx := t.Context()
	ns := newWorkspaceNamespace(t, s, "acme")
	fence := ns.Fence()
	ws := lockTestWorkspace(t, s, ns, createTestWorkspace(t, s, ns, "network"), "alice")
	in := newPendingVersion(t, ws, ws.Lock.ID, stateInput("lin-1", "v1", 43))
	in.Origin = identity.StateOrigin{Job: "job-a", Commit: ""}
	version := finalizedVersion(createPendingVersion(t, s, ns, in), now().Add(time.Hour), "v1")
	whole := jobClaim{id: "clm-w", job: "job-a", base: "", lease: time.Time{}, strict: workspace.StrictWholeWorkspace}
	insertJobClaim(t, s, fence, ws.ID, whole)
	commit := workspace.ClaimFinalize{
		Expect:       "",
		ClaimID:      whole.id,
		Now:          now().Add(time.Hour),
		AllAddresses: true,
		Addresses:    nil,
	}
	if err := finalizeRecorded(t, s, fence, version); !errors.Is(err, workspace.ErrWholeUnitLocked) {
		t.Fatalf("unbound finalize under a whole-workspace claim = %v, want ErrWholeUnitLocked", err)
	}
	if err := s.FinalizeStateVersionForClaim(ctx, version, fence, commit); err != nil {
		t.Fatalf("finalize of the first version: %v", err)
	}

	assertLastSerial(t, s, ws.ID, whole.id, 43)
	touches := touchesOf(t, s, fence, ws.ID)
	if len(touches) != 1 || !touches[0].All || touches[0].Version != version.ID {
		t.Fatalf("touches = %+v, want one whole-workspace touch", touches)
	}
	current, err := s.LatestStateVersionOfClaim(ctx, ws.ID, "clm-w")
	if err != nil || current.ID != version.ID {
		t.Fatalf("version of the claim = %s, %v; want %s", current.ID, err, version.ID)
	}
}

// testLatestVersionOfClaim proves that the last version of a claim is the last one
// that the claim committed on the workspace, with the job and the attempt of its
// declare. A pending version, a version with no claim, another claim, another
// workspace and an empty claim ID give no version.
func testLatestVersionOfClaim(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	w := newClaimFinalizeWorld(t, s)
	fence := w.ns.Fence()

	wantNone := func(step string, ws workspace.ID, claim string) {
		t.Helper()

		if sv, err := s.LatestStateVersionOfClaim(t.Context(), ws, claim); !errors.Is(
			err, workspace.ErrStateVersionNotFound,
		) {
			t.Fatalf("%s: last version of claim %q = %s, %v, want ErrStateVersionNotFound", step, claim, sv.ID, err)
		}
	}

	wantNone("before the first commit", w.ws.ID, w.claimID)

	if err := finalizeForClaim(t, s, fence, w.version, w.claimAt(w.claimID)); err != nil {
		t.Fatalf("first finalize: %v", err)
	}

	want := w.version

	for serial := int64(3); serial <= 4; serial++ {
		content := "v" + strconv.FormatInt(serial, 10)
		in := newPendingVersion(t, w.ws, w.ws.Lock.ID, stateInput("lin-1", content, serial))
		in.Origin = identity.StateOrigin{Job: "job-a", Commit: ""}
		in = in.WithAttempt(identity.NewJobAttempt("op-a", serial))
		// The last two commits ask for one finalize time. The store stamps the later
		// commit after the earlier one, so the order of the commits decides.
		next := finalizedVersion(createPendingVersion(t, s, w.ns, in), now().Add(2*time.Hour), content)

		expect := w.claimAt(w.claimID)
		expect.Expect = want.ID

		if err := finalizeForClaim(t, s, fence, next, expect); err != nil {
			t.Fatalf("finalize of serial %d: %v", serial, err)
		}

		want = next
	}

	plain := newPendingVersion(t, w.ws, w.ws.Lock.ID, stateInput("lin-1", "v5", 5))
	plain.Origin = want.Origin
	createPendingVersion(t, s, w.ns, plain)

	got, err := s.LatestStateVersionOfClaim(t.Context(), w.ws.ID, w.claimID)
	if err != nil || got.ID != want.ID || got.Status != workspace.StatusFinalized ||
		got.Origin.Job != "job-a" || got.Attempt() != identity.NewJobAttempt("op-a", 4) {
		t.Fatalf("last version = %s %s of %+v, %v, want %s of job-a and op-a/4",
			got.ID, got.Status, got.Origin, err, want.ID)
	}

	wantNone("another claim", w.ws.ID, "clm-b")
	wantNone("another workspace", w.other.ID, w.claimID)
	wantNone("no claim", w.ws.ID, "")
}

// touchesOf returns the touches of the workspace ws.
func touchesOf(t *testing.T, s ClaimFinalizeStore, fence namespace.Fence, ws workspace.ID) []workspace.ClaimTouch {
	t.Helper()

	var touches []workspace.ClaimTouch

	err := s.WithClaims(t.Context(), ws, fence, func(tx workspace.ClaimTx) error {
		var err error

		touches, err = tx.Touches(t.Context())

		return err
	})
	if err != nil {
		t.Fatalf("touches of %s: %v", ws, err)
	}

	return touches
}

// testClaimFinalizeTouch proves that a commit records its changed addresses, or every
// address, with the finalize time of the stored version, also when the caller holds an
// earlier time. A commit that changes no address records no touch.
func testClaimFinalizeTouch(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	w := newClaimFinalizeWorld(t, s)
	fence := w.ns.Fence()

	first := w.claimAt(w.claimID)
	first.Addresses = []string{"null_resource.b", "null_resource.a", "null_resource.b"}

	if err := finalizeForClaim(t, s, fence, w.version, first); err != nil {
		t.Fatalf("first finalize: %v", err)
	}

	commit := func(serial int64, expect workspace.StateVersionID, all bool) workspace.StateVersion {
		t.Helper()

		content := "v" + strconv.FormatInt(serial, 10)
		in := newPendingVersion(t, w.ws, w.ws.Lock.ID, stateInput("lin-1", content, serial))
		in.Origin = w.version.Origin
		// The clock of the caller is behind the first commit.
		sv := finalizedVersion(createPendingVersion(t, s, w.ns, in), now(), content)

		c := w.claimAt(w.claimID)
		c.Expect, c.AllAddresses = expect, all

		if err := finalizeForClaim(t, s, fence, sv, c); err != nil {
			t.Fatalf("finalize of serial %d: %v", serial, err)
		}

		return sv
	}

	second := commit(3, w.version.ID, false)
	third := commit(4, second.ID, true)

	want := map[workspace.StateVersionID][]string{
		w.version.ID: {"null_resource.a", "null_resource.b"}, third.ID: {},
	}

	touches := touchesOf(t, s, fence, w.ws.ID)
	if len(touches) != len(want) {
		t.Fatalf("touches = %+v, want one of %s and one of %s", touches, w.version.ID, third.ID)
	}

	for _, touch := range touches {
		stored, err := s.GetStateVersion(t.Context(), touch.Version)
		if err != nil {
			t.Fatalf("read the version of a touch: %v", err)
		}

		addresses, ok := want[touch.Version]
		if !ok || !slices.Equal(touch.Addresses, addresses) || touch.All != (touch.Version == third.ID) ||
			!touch.FinalizedAt.Equal(stored.FinalizedAt) {
			t.Fatalf("touch = %+v, want %v at %s", touch, addresses, stored.FinalizedAt)
		}
	}
}

// testClaimFinalizeTouchRefused proves that the touch and the version commit together:
// a touch that the store refuses leaves the version pending, with no current version
// and no touch, and the same finalize with a valid touch then commits.
func testClaimFinalizeTouchRefused(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	w := newClaimFinalizeWorld(t, s)
	fence := w.ns.Fence()

	commit := w.claimAt(w.claimID)
	commit.Addresses, commit.AllAddresses = []string{"null_resource.a"}, true

	if err := finalizeForClaim(t, s, fence, w.version, commit); !errors.Is(err, workspace.ErrClaimInvalid) {
		t.Fatalf("finalize with an invalid touch = %v, want ErrClaimInvalid", err)
	}

	stored, err := s.GetStateVersion(t.Context(), w.version.ID)
	if err != nil || stored.Status != workspace.StatusPending {
		t.Fatalf("version after the refused touch = %s, %v, want pending", stored.Status, err)
	}

	if cur, err := s.CurrentStateVersion(t.Context(), w.ws.ID); err != nil || cur.ID != w.base.ID {
		t.Fatalf("current version after the refused touch = %s, %v, want %s", cur.ID, err, w.base.ID)
	}

	if touches := touchesOf(t, s, fence, w.ws.ID); len(touches) != 0 {
		t.Fatalf("touches after the refused touch = %+v, want none", touches)
	}

	assertLastSerial(t, s, w.ws.ID, w.claimID, noClientSerial)

	commit.AllAddresses = false

	if err := s.FinalizeStateVersionForClaim(t.Context(), w.version, fence, commit); err != nil {
		t.Fatalf("the same finalize with a valid touch: %v", err)
	}

	assertLastSerial(t, s, w.ws.ID, w.claimID, w.version.Serial)

	if touches := touchesOf(t, s, fence, w.ws.ID); len(touches) != 1 || touches[0].Version != w.version.ID {
		t.Fatalf("touches = %+v, want one of %s", touches, w.version.ID)
	}
}

// testClaimFinalizeEnded proves a claim that ended before the finalize
// transaction stops the commit: the version stays pending and the current
// version does not change.
func testClaimFinalizeEnded(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	w := newClaimFinalizeWorld(t, s)

	if _, err := s.EndClaimsByJob(t.Context(), w.ns.Fence(), "job-a", workspace.ClaimEndedByJob, now()); err != nil {
		t.Fatalf("end claim: %v", err)
	}

	err := finalizeForClaim(t, s, w.ns.Fence(), w.version, w.claimAt(w.claimID))
	if !errors.Is(err, workspace.ErrClaimEnded) {
		t.Fatalf("finalize under an ended claim: err = %v, want ErrClaimEnded", err)
	}

	w.assertNothingWritten(t, s, w.version.ID)
}

// testClaimFinalizeNotTheClaim proves the finalize refuses each claim that is
// not the live claim of the origin job of the version on its workspace: a
// claim of another job, a claim of the job on another workspace, a claim that
// does not exist, and a version with no origin job. Each writes nothing.
func testClaimFinalizeNotTheClaim(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	w := newClaimFinalizeWorld(t, s)
	fence := w.ns.Fence()

	insertJobClaim(
		t,
		s,
		fence,
		w.ws.ID,
		jobClaim{id: "clm-b", job: "job-b", base: w.base.ID, lease: time.Time{}, strict: workspace.StrictNone},
	)
	insertJobClaim(t, s, fence, w.other.ID, jobClaim{
		id: "clm-a-other", job: "job-a", base: w.base.ID, lease: time.Time{}, strict: workspace.StrictNone,
	})

	for _, id := range []string{"clm-b", "clm-a-other", "clm-missing", ""} {
		err := finalizeForClaim(t, s, fence, w.version, w.claimAt(id))
		if !errors.Is(err, workspace.ErrClaimEnded) {
			t.Fatalf("finalize under claim %q: err = %v, want ErrClaimEnded", id, err)
		}

		w.assertNothingWritten(t, s, w.version.ID)
	}

	in := newPendingVersion(t, w.ws, w.ws.Lock.ID, stateInput("lin-1", "v2", 2))
	noJob := finalizedVersion(createPendingVersion(t, s, w.ns, in), now().Add(time.Hour), "v2")

	err := finalizeForClaim(t, s, fence, noJob, w.claimAt(w.claimID))
	if !errors.Is(err, workspace.ErrClaimEnded) {
		t.Fatalf("finalize of a version with no origin job: err = %v, want ErrClaimEnded", err)
	}

	w.assertNothingWritten(t, s, noJob.ID)
}

// testClaimFinalizeKeepsChecks proves the claim check adds a check and removes
// none: under a live claim, a stale fence is ErrFenced and another current
// version is ErrConcurrentModification, and both write nothing.
func testClaimFinalizeKeepsChecks(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	w := newClaimFinalizeWorld(t, s)
	stale := namespace.Fence{Namespace: w.ns.Name, FailoverVersion: w.ns.FailoverVersion + 1}

	err := s.FinalizeStateVersionForClaim(t.Context(), w.version, stale, w.claimAt(w.claimID))
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("finalize under a stale fence: err = %v, want ErrFenced", err)
	}

	w.assertNothingWritten(t, s, w.version.ID)

	expectOther := w.claimAt(w.claimID)
	expectOther.Expect = "sv-other"

	err = finalizeForClaim(t, s, w.ns.Fence(), w.version, expectOther)
	if !errors.Is(err, workspace.ErrConcurrentModification) {
		t.Fatalf("finalize expecting another version: err = %v, want ErrConcurrentModification", err)
	}

	w.assertNothingWritten(t, s, w.version.ID)
}

// testClaimFinalizeDuringStrict proves that a finalize with no claim writes
// nothing while a strict claim is live on the workspace, and names the claim. A
// strict claim of another workspace and an ended one stop nothing.
func testClaimFinalizeDuringStrict(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	ctx := t.Context()
	w := newClaimFinalizeWorld(t, s)
	fence := w.ns.Fence()

	insertJobClaim(t, s, fence, w.other.ID, jobClaim{
		id: "clm-other", job: "job-o", base: w.base.ID, lease: time.Time{}, strict: workspace.StrictDataSource,
	})
	insertJobClaim(t, s, fence, w.ws.ID, jobClaim{
		id: "clm-s", job: "job-s", base: w.base.ID, lease: time.Time{}, strict: workspace.StrictDataSource,
	})

	if _, err := s.RecordUploadAttempt(ctx, w.version.ID, w.version.Content, fence); err != nil {
		t.Fatalf("record the attempt: %v", err)
	}

	for name, finalize := range map[string]func() error{
		"plain":     func() error { return s.FinalizeStateVersion(ctx, w.version, fence) },
		"expecting": func() error { return s.FinalizeStateVersionExpecting(ctx, w.version, fence, w.base.ID) },
	} {
		err := finalize()

		held, ok := errors.AsType[*workspace.WholeUnitHeldError](err)
		if !ok || !errors.Is(err, workspace.ErrWholeUnitLocked) || held.Claim != "clm-s" || held.Job != "job-s" ||
			held.Case != workspace.StrictDataSource {
			t.Fatalf("%s finalize during a strict claim: err = %v, want the claim clm-s", name, err)
		}

		w.assertNothingWritten(t, s, w.version.ID)
	}

	if _, err := s.EndClaimsByJob(ctx, fence, "job-s", workspace.ClaimEndedByJob, now()); err != nil {
		t.Fatalf("end the claim: %v", err)
	}

	if err := s.FinalizeStateVersion(ctx, w.version, fence); err != nil {
		t.Fatalf("finalize after the end of the strict claim: %v", err)
	}
}

// testClaimFinalizeOwnStrict proves that the job of the live strict claim commits
// its own version with no claim.
func testClaimFinalizeOwnStrict(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	ctx := t.Context()
	w := newClaimFinalizeWorld(t, s)
	fence := w.ns.Fence()

	insertJobClaim(t, s, fence, w.ws.ID, jobClaim{
		id:     "clm-own",
		job:    w.version.Origin.Job,
		base:   w.base.ID,
		lease:  time.Time{},
		strict: workspace.StrictDataSource,
	})

	if _, err := s.RecordUploadAttempt(ctx, w.version.ID, w.version.Content, fence); err != nil {
		t.Fatalf("record the attempt: %v", err)
	}

	if err := s.FinalizeStateVersion(ctx, w.version, fence); err != nil {
		t.Fatalf("finalize of the job of the strict claim: %v", err)
	}
}

// testRestoreDuringStrict proves that the finalize of a restore writes nothing
// while a strict claim is live on the workspace: no version becomes current and
// no audit entry says that a restore happened.
func testRestoreDuringStrict(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	ctx := t.Context()
	f := newRestoreFixture(t, s)
	fence := f.ns.Fence()

	insertJobClaim(t, s, fence, f.restored.Workspace, jobClaim{
		id: "clm-s", job: "job-s", base: f.source.ID, lease: time.Time{}, strict: workspace.StrictDataSource,
	})

	err := s.FinalizeRestore(ctx, f.restored, fence, nil, restoreEntryFor(f.ns.Name, f.restored))
	if held, ok := errors.AsType[*workspace.WholeUnitHeldError](err); !ok || held.Claim != "clm-s" {
		t.Fatalf("restore during a strict claim: err = %v, want the claim clm-s", err)
	}

	if cur, curErr := s.CurrentStateVersion(ctx, f.restored.Workspace); curErr != nil || cur.ID != f.source.ID {
		t.Fatalf("current = %s, %v, want the source %s", cur.ID, curErr, f.source.ID)
	}

	if got := restoreEntries(t, s, f.ns.Name); len(got) != 0 {
		t.Fatalf("restore entries = %+v, want none", got)
	}
}

// testClaimFinalizeLease proves the lease clause of the claim lookup against a
// hostile row: a claim of a job that has a lease end. A lease that ended before
// ClaimFinalize.Now, and a lease that ends at Now, are not live: each is
// ErrClaimEnded and writes nothing. A lease that ends after Now commits.
func testClaimFinalizeLease(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	forcer, ok := s.(ClaimLeaseForcer)
	if !ok {
		t.Skip("the store cannot plant a lease on a claim of a job")
	}

	w := newClaimFinalizeWorld(t, s)
	fence := w.ns.Fence()
	at := w.claimAt(w.claimID).Now

	insertJobClaim(t, s, fence, w.ws.ID, jobClaim{
		id: "clm-lease-past", job: "job-a", base: w.base.ID, lease: time.Time{}, strict: workspace.StrictNone,
	})
	insertJobClaim(t, s, fence, w.ws.ID, jobClaim{
		id: "clm-lease-now", job: "job-a", base: w.base.ID, lease: time.Time{}, strict: workspace.StrictNone,
	})
	insertJobClaim(t, s, fence, w.ws.ID, jobClaim{
		id: "clm-lease-later", job: "job-a", base: w.base.ID, lease: time.Time{}, strict: workspace.StrictNone,
	})

	for id, end := range map[string]time.Time{
		"clm-lease-past":  at.Add(-time.Minute),
		"clm-lease-now":   at,
		"clm-lease-later": at.Add(time.Minute),
	} {
		if err := forcer.ForceClaimLease(t.Context(), id, end); err != nil {
			t.Fatalf("plant lease on %q: %v", id, err)
		}
	}

	for _, id := range []string{"clm-lease-past", "clm-lease-now"} {
		err := finalizeForClaim(t, s, fence, w.version, w.claimAt(id))
		if !errors.Is(err, workspace.ErrClaimEnded) {
			t.Fatalf("finalize under claim %q: err = %v, want ErrClaimEnded", id, err)
		}

		w.assertNothingWritten(t, s, w.version.ID)
	}

	if err := finalizeForClaim(t, s, fence, w.version, w.claimAt("clm-lease-later")); err != nil {
		t.Fatalf("finalize under a claim whose lease ends later: %v", err)
	}
}

// testClaimFinalizeWrapperClaim proves the lookup refuses a claim with no job
// even when the version has no origin job either. Without the clause, two
// empty job names would match each other.
func testClaimFinalizeWrapperClaim(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	w := newClaimFinalizeWorld(t, s)
	fence := w.ns.Fence()

	insertJobClaim(
		t,
		s,
		fence,
		w.ws.ID,
		jobClaim{
			id: "clm-wrapper", job: "", base: w.base.ID, lease: w.claimAt("").Now.Add(time.Hour),
			strict: workspace.StrictNone,
		},
	)

	in := newPendingVersion(t, w.ws, w.ws.Lock.ID, stateInput("lin-1", "v3", 2))
	noJob := finalizedVersion(createPendingVersion(t, s, w.ns, in), now().Add(time.Hour), "v3")

	err := finalizeForClaim(t, s, fence, noJob, w.claimAt("clm-wrapper"))
	if !errors.Is(err, workspace.ErrClaimEnded) {
		t.Fatalf("finalize under a wrapper claim of a version with no origin job: err = %v, want ErrClaimEnded", err)
	}

	w.assertNothingWritten(t, s, noJob.ID)
}

// testClaimFinalizeUnsealed proves the sealed guard of the store: a version
// that is not sealed is ErrSealedContent under a live claim, and the store
// writes nothing. The service seals each blob; the store refuses an unsealed
// version for a caller that skips the service.
func testClaimFinalizeUnsealed(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	w := newClaimFinalizeWorld(t, s)
	unsealed := w.version
	unsealed.Sealed = false

	err := finalizeForClaim(t, s, w.ns.Fence(), unsealed, w.claimAt(w.claimID))
	if !errors.Is(err, workspace.ErrSealedContent) {
		t.Fatalf("finalize of an unsealed version: err = %v, want ErrSealedContent", err)
	}

	w.assertNothingWritten(t, s, w.version.ID)
}

// testClaimFinalizeIncompleteRecord proves that the merge record and the
// finalize are one transaction: a record with no time cannot form its audit
// entry, so the finalize fails and the version stays pending. A finalize with
// the time then commits.
func testClaimFinalizeIncompleteRecord(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	w := newClaimFinalizeWorld(t, s)
	noTime := w.claimAt(w.claimID)
	noTime.Now = time.Time{}

	if err := finalizeForClaim(t, s, w.ns.Fence(), w.version, noTime); err == nil {
		t.Fatal("finalize with a merge record with no time: err = nil, want an error")
	}

	w.assertNothingWritten(t, s, w.version.ID)
	assertLastSerial(t, s, w.ws.ID, w.claimID, noClientSerial)

	if err := finalizeForClaim(t, s, w.ns.Fence(), w.version, w.claimAt(w.claimID)); err != nil {
		t.Fatalf("finalize with the time: %v", err)
	}
}

// testClaimFinalizeClaimRowTaken proves the row count check of the claim
// write: a version row that already holds a claim ID is not written again,
// the finalize is ErrConcurrentModification, and the store writes nothing.
func testClaimFinalizeClaimRowTaken(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	forcer, ok := s.(VersionClaimForcer)
	if !ok {
		t.Skip("the store cannot plant a claim on a version row")
	}

	w := newClaimFinalizeWorld(t, s)
	if err := forcer.ForceVersionClaim(t.Context(), w.version.ID, "clm-planted"); err != nil {
		t.Fatalf("plant a claim on the version row: %v", err)
	}

	err := finalizeForClaim(t, s, w.ns.Fence(), w.version, w.claimAt(w.claimID))
	if !errors.Is(err, workspace.ErrConcurrentModification) {
		t.Fatalf("finalize of a version row with a claim: err = %v, want ErrConcurrentModification", err)
	}

	w.assertNothingWritten(t, s, w.version.ID)
}
