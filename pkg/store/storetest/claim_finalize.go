package storetest

import (
	"errors"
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
			name: "a finalize under an ended claim is ErrClaimEnded and writes nothing",
			test: testClaimFinalizeEnded,
		},
		{
			name: "a finalize under a claim of another job or workspace, or no claim, is ErrClaimEnded",
			test: testClaimFinalizeNotTheClaim,
		},
		{
			name: "a finalize under a live claim keeps the fence and the expected current version checks",
			test: testClaimFinalizeKeepsChecks,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newStore(t))
		})
	}
}

// claimFinalizeWorld is a locked workspace with a pending version that the
// job job-a declared, and the accepted claim of job-a on the workspace.
type claimFinalizeWorld struct {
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
	w := createTestWorkspace(t, s, ns, "network")
	other := createTestWorkspace(t, s, ns, "storage")
	locked := lockTestWorkspace(t, s, ns, w, "alice")

	in := newPendingVersion(t, locked, locked.Lock.ID, stateInput("lin-1", "v1", 1))
	in.Origin = identity.StateOrigin{Job: "job-a", Commit: ""}
	pending := createPendingVersion(t, s, ns, in)

	insertJobClaim(t, s, ns.Fence(), w.ID, jobClaim{id: "clm-a", job: "job-a"})

	return claimFinalizeWorld{
		ns: ns, ws: locked, other: other,
		version: finalizedVersion(pending, now().Add(time.Hour), "v1"), claimID: "clm-a",
	}
}

// jobClaim names a claim and the job that holds it.
type jobClaim struct {
	id  string
	job string
}

// insertJobClaim stores the accepted claim jc on the workspace ws.
func insertJobClaim(t *testing.T, s ClaimFinalizeStore, fence namespace.Fence, ws workspace.ID, jc jobClaim) {
	t.Helper()

	ctx := t.Context()
	id, job := jc.id, jc.job
	claim := workspace.Claim{
		ID: id, WorkspaceID: ws, Base: "sv-base", Addresses: []string{"null_resource.a"}, Principal: "alice",
		JobID: job, Trigger: "", State: workspace.ClaimAccepted, BlockerID: "", OverlapAddress: "",
		StartedAt: now(), EndedAt: time.Time{}, LeaseEndsAt: time.Time{}, RenewedAt: time.Time{},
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

// claimAt returns the claim finalize of id with no expected current version.
func claimAt(id string) workspace.ClaimFinalize {
	return workspace.ClaimFinalize{Expect: "", ClaimID: id, Now: now().Add(time.Hour)}
}

// testClaimFinalizeLive proves a finalize under the live claim of the job
// that declared the version commits the version.
func testClaimFinalizeLive(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	w := newClaimFinalizeWorld(t, s)

	if err := finalizeForClaim(t, s, w.ns.Fence(), w.version, claimAt(w.claimID)); err != nil {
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

// testClaimFinalizeEnded proves a claim that ended before the finalize
// transaction stops the commit: the version stays pending and the workspace
// has no current state.
func testClaimFinalizeEnded(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	w := newClaimFinalizeWorld(t, s)

	if _, err := s.EndClaimsByJob(t.Context(), w.ns.Fence(), "job-a", now()); err != nil {
		t.Fatalf("end claim: %v", err)
	}

	err := finalizeForClaim(t, s, w.ns.Fence(), w.version, claimAt(w.claimID))
	if !errors.Is(err, workspace.ErrClaimEnded) {
		t.Fatalf("finalize under an ended claim: err = %v, want ErrClaimEnded", err)
	}

	assertPendingAndNoCurrent(t, s, w.ws.ID, w.version.ID)
}

// testClaimFinalizeNotTheClaim proves the finalize refuses each claim that is
// not the live claim of the origin job of the version on its workspace: a
// claim of another job, a claim of the job on another workspace, a claim that
// does not exist, and a version with no origin job. Each writes nothing.
func testClaimFinalizeNotTheClaim(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	w := newClaimFinalizeWorld(t, s)
	fence := w.ns.Fence()

	insertJobClaim(t, s, fence, w.ws.ID, jobClaim{id: "clm-b", job: "job-b"})
	insertJobClaim(t, s, fence, w.other.ID, jobClaim{id: "clm-a-other", job: "job-a"})

	for _, id := range []string{"clm-b", "clm-a-other", "clm-missing", ""} {
		err := finalizeForClaim(t, s, fence, w.version, claimAt(id))
		if !errors.Is(err, workspace.ErrClaimEnded) {
			t.Fatalf("finalize under claim %q: err = %v, want ErrClaimEnded", id, err)
		}

		assertPendingAndNoCurrent(t, s, w.ws.ID, w.version.ID)
	}

	in := newPendingVersion(t, w.ws, w.ws.Lock.ID, stateInput("lin-1", "v2", 1))
	noJob := finalizedVersion(createPendingVersion(t, s, w.ns, in), now().Add(time.Hour), "v2")

	err := finalizeForClaim(t, s, fence, noJob, claimAt(w.claimID))
	if !errors.Is(err, workspace.ErrClaimEnded) {
		t.Fatalf("finalize of a version with no origin job: err = %v, want ErrClaimEnded", err)
	}

	assertPendingAndNoCurrent(t, s, w.ws.ID, noJob.ID)
}

// testClaimFinalizeKeepsChecks proves the claim check adds a check and removes
// none: under a live claim, a stale fence is ErrFenced and another current
// version is ErrConcurrentModification, and both write nothing.
func testClaimFinalizeKeepsChecks(t *testing.T, s ClaimFinalizeStore) {
	t.Helper()

	w := newClaimFinalizeWorld(t, s)
	stale := namespace.Fence{Namespace: w.ns.Name, FailoverVersion: w.ns.FailoverVersion + 1}

	err := s.FinalizeStateVersionForClaim(t.Context(), w.version, stale, claimAt(w.claimID))
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("finalize under a stale fence: err = %v, want ErrFenced", err)
	}

	assertPendingAndNoCurrent(t, s, w.ws.ID, w.version.ID)

	expectOther := claimAt(w.claimID)
	expectOther.Expect = "sv-other"

	err = finalizeForClaim(t, s, w.ns.Fence(), w.version, expectOther)
	if !errors.Is(err, workspace.ErrConcurrentModification) {
		t.Fatalf("finalize expecting another version: err = %v, want ErrConcurrentModification", err)
	}

	assertPendingAndNoCurrent(t, s, w.ws.ID, w.version.ID)
}
