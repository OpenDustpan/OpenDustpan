package workspace_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type fenceStage struct {
	f     sealFixture
	w     workspace.Workspace
	cur   workspace.StateVersion
	fence namespace.Fence
}

func unlockedFenceStage(t *testing.T, doc string) *fenceStage {
	t.Helper()
	f := newSealFixture(t)
	f.pushSealed(t, doc, nil, 1)
	ctx := t.Context()
	w, err := f.sealed.GetByID(ctx, f.ws.ID)
	if err != nil || w.Lock.Locked() {
		t.Fatalf("ordinary unlock: locked %t, %v", w.Lock.Locked(), err)
	}
	cur, err := f.store.CurrentStateVersion(ctx, w.ID)
	if err != nil {
		t.Fatalf("current state: %v", err)
	}
	ns, err := f.namespaces.WritableHere(ctx, w.Ref.Namespace)
	if err != nil {
		t.Fatalf("writable namespace: %v", err)
	}

	return &fenceStage{f: f, w: w, cur: cur, fence: ns.Fence()}
}

func (s *fenceStage) unchanged(t *testing.T, pending int) {
	t.Helper()
	after, err := s.f.sealed.GetByID(t.Context(), s.w.ID)
	if err != nil || after != s.w {
		t.Fatalf("workspace changed during staging: %v", err)
	}
	cur, err := s.f.store.CurrentStateVersion(t.Context(), s.w.ID)
	if err != nil || cur.ID != s.cur.ID || pendingCount(s.f.store) != pending {
		t.Fatalf("current state %s, pending count %d, error %v", cur.ID, pendingCount(s.f.store), err)
	}
}

func TestStageFenceWithoutLock(t *testing.T) {
	t.Parallel()
	s := unlockedFenceStage(t, stateDoc)
	ctx := t.Context()
	sv, err := s.f.sealed.StageFenceForTest(ctx, s.w, s.cur, "admin", s.fence)
	if err != nil {
		t.Fatal(err)
	}
	s.unchanged(t, 1)
	row, err := s.f.store.GetStateVersion(ctx, sv.ID)
	if err != nil || row.Status != workspace.StatusPending || row.Content != sv.Content ||
		row.ClientEncrypted != workspace.ClientEncryptedUnknown {
		t.Fatalf("stage did not leave the pending row for %s: %v", sv.ID, err)
	}
	assertStagedFence(t, &sv)
	assertBlobHidesState(t, s.f, sv)
	doc := readFenced(t, s.f.sealed, sv)
	if sv.Lineage == "" || sv.Lineage == s.cur.Lineage || string(doc["lineage"]) != "\""+sv.Lineage+"\"" ||
		!strings.Contains(string(doc["resources"]), "null_resource") {
		t.Fatal("uploaded candidate lost the resource or did not change lineage")
	}
}

func assertStagedFence(t *testing.T, sv *workspace.StateVersion) {
	t.Helper()

	if sv.Status != workspace.StatusFinalized || sv.ClientEncrypted != workspace.ClientEncryptedNo || sv.Size < 1 ||
		sv.FenceBy != "admin" || sv.LockID != "" || sv.UnlockedWrite || !sv.Sealed {
		t.Fatal("expected a sealed fence candidate without a lock or unlocked-write override")
	}
}

func TestStageFenceRefusesWithoutPendingRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		doc   string
		alter func(s *fenceStage)
		want  error
	}{
		{"client encrypted", envelope, func(*fenceStage) {}, workspace.ErrClientEncrypted},
		{"other namespace", stateDoc, func(s *fenceStage) { s.fence.Namespace = "other" }, namespace.ErrFenced},
		{"stale fence", stateDoc, func(s *fenceStage) { s.fence.FailoverVersion++ }, namespace.ErrFenced},
		{"foreign current", stateDoc, func(s *fenceStage) { s.cur.Workspace = "ws-other" }, workspace.ErrInvalidState},
		{"pending current", stateDoc, func(s *fenceStage) { s.cur.Status = workspace.StatusPending }, workspace.ErrInvalidState},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := unlockedFenceStage(t, tc.doc)
			tc.alter(s)
			_, err := s.f.sealed.StageFenceForTest(t.Context(), s.w, s.cur, "admin", s.fence)
			if !errors.Is(err, tc.want) {
				t.Fatalf("stage: %v, want %v", err, tc.want)
			}
			s.unchanged(t, 0)
		})
	}
}

func TestStageFenceFailedPutWithoutLock(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	if _, err := f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatal(err)
	}
	if err := f.push(t, newState("lin-old", 1, smallDoc), smallDoc); err != nil {
		t.Fatal(err)
	}
	w, err := f.svc.Unlock(ctx, f.ws.ID, "alice")
	if err != nil {
		t.Fatal(err)
	}
	cur, err := f.store.CurrentStateVersion(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	ns, err := f.namespaces.WritableHere(ctx, w.Ref.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	svc, puts := failedFenceService(t, f)
	_, err = svc.StageFenceForTest(ctx, w, cur, "admin", ns.Fence())
	if !errors.Is(err, errPutFailed) {
		t.Fatalf("stage: %v, want failed put", err)
	}
	assertFailedFenceCleanup(t, f, puts)
	after, err := f.store.CurrentStateVersion(ctx, w.ID)
	if err != nil || after.ID != cur.ID {
		t.Fatalf("current after failure: %s, %v", after.ID, err)
	}
}
