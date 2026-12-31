package storetest

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// WriteHoldState writes a version under a real claim for jobtest.RunHoldState.
func WriteHoldState(t *testing.T, h jobtest.RecorderHarness, pc job.PhaseClaim, unit identity.Object, mode string) {
	t.Helper()

	if unit.Tool() == "pulumi" {
		s, ok := h.Namespaces.(UpdatesStore)
		if !ok {
			t.Fatal("the store has no update port")
		}
		writeHoldCheckpoint(t, s, pc, mode)

		return
	}

	s, ok := h.Namespaces.(ClaimFinalizeStore)
	if !ok {
		t.Fatal("the store needs the workspace and claim ports")
	}
	ns, err := s.GetNamespace(t.Context(), pc.Fence.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.GetWorkspaceByID(t.Context(), workspace.ID(unit.UnitID()))
	if err != nil {
		t.Fatal(err)
	}
	w.Lock = workspace.Lock{
		LockedAt: now(), ID: "lock-apply", Holder: "runner", Reason: "apply",
		TokenID: "tok-apply", JobID: string(pc.Job),
	}
	w.Revision++
	if saveErr := s.SaveWorkspace(t.Context(), w, pc.Fence); saveErr != nil {
		t.Fatal(saveErr)
	}
	sv := newPendingVersion(t, w, w.Lock.ID, stateInput("l1", "v1", 1))
	sv.Origin.Job = string(pc.Job)
	sv = sv.WithAttempt(identity.NewJobAttempt(string(pc.Claim.Operation), pc.Claim.Token))
	pending := createPendingVersion(t, s, ns, sv)
	if mode == "partial" {
		return
	}

	commit := holdSnapshotClaim(t, s, w.ID, pc.Job)
	if finErr := finalizeForClaim(t, s, pc.Fence, finalizedVersion(pending, now(), "v1"), commit); finErr != nil {
		t.Fatal(finErr)
	}

	if mode != "refused" {
		return
	}

	// A later state write of the same attempt is refused. The stored version
	// stays, but the last write of the attempt did not save.
	refused := newPendingVersion(t, w, w.Lock.ID, stateInput("l1", "v2", 1))
	refused.Origin.Job = string(pc.Job)
	refused = refused.WithAttempt(identity.NewJobAttempt(string(pc.Claim.Operation), pc.Claim.Token))
	refused = createPendingVersion(t, s, ns, refused)
	next := holdSnapshotClaim(t, s, w.ID, pc.Job)
	if finErr := finalizeForClaim(t, s, pc.Fence, finalizedVersion(refused, now(), "v2"), next); finErr == nil {
		t.Fatal("a stale state write of the attempt was not refused")
	}
}

func holdSnapshotClaim(t *testing.T, s ClaimFinalizeStore, ws workspace.ID, id job.ID) workspace.ClaimFinalize {
	t.Helper()
	// The job already holds the workspace. A plain finalize must fail even
	// when the pending version names that job and its durable attempt.
	claims, err := s.ListClaims(t.Context(), ws)
	if err != nil {
		t.Fatal(err)
	}
	if len(claims) != 1 || claims[0].JobID != string(id) || claims[0].StrictCase != workspace.StrictWholeWorkspace {
		t.Fatalf("want the whole-workspace claim of job %s, got %+v", id, claims)
	}
	return workspace.ClaimFinalize{
		Expect: claims[0].Base, ClaimID: claims[0].ID, Now: now(), Addresses: nil, AllAddresses: true,
	}
}

// writeHoldCheckpoint writes the checkpoint of a job or the batches that
// the tool sent before the checkpoint.
func writeHoldCheckpoint(t *testing.T, s UpdatesStore, pc job.PhaseClaim, mode string) {
	t.Helper()

	ref, err := stack.ParseRef("acme", "web", "prod")
	if err != nil {
		t.Fatal(err)
	}

	f := fixture{s: s, ref: ref, fence: pc.Fence}
	u := f.create(t, ref, "u1", mutating())
	u.JobID = string(pc.Job)
	journal := mode == "partial" || mode == "journal"
	if journal {
		u.JournalVersion = 1
	}

	u = f.start(t, u)
	if journal {
		row := journalRow(t, s, u, 1, 1)
		if _, putErr := s.PutJournalRow(t.Context(), row, pc.Fence); putErr != nil {
			t.Fatal(putErr)
		}

		if mode == "partial" {
			return
		}

		_, err = s.PutBuiltCheckpoint(t.Context(), f.checkpoint(t, u, 0, "{}"), pc.Fence)
	} else {
		_, err = s.PutCheckpoint(t.Context(), f.checkpoint(t, u, 1, "{}"), pc.Fence)
	}
	if err != nil {
		t.Fatal(err)
	}

	if mode == "refused" {
		bad := f.checkpoint(t, u, 2, "{}")
		bad.BlobKey = ""
		if _, refuseErr := s.PutCheckpoint(t.Context(), bad, pc.Fence); refuseErr == nil {
			t.Fatal("a checkpoint without a blob key was not refused")
		}
	}

	f.end(t, u, stack.StatusSucceeded)
}
