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

	s, ok := h.Namespaces.(WorkspaceStore)
	if !ok {
		t.Fatal("the store has no workspace port")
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

	if finErr := finalizeRecorded(t, s, pc.Fence, finalizedVersion(pending, now(), "v1")); finErr != nil {
		t.Fatal(finErr)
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

	f.end(t, u, stack.StatusSucceeded)
}
