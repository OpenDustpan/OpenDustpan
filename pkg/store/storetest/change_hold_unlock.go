package storetest

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// forceUnlockPaths calls each commit directly. The hold opens after the
// caller prepares the release, so a check in the service cannot stop it.
func forceUnlockPaths() []holdPath {
	return []holdPath{
		{name: "force-unlock without state", goesOn: false, prepare: prepareEmptyRelease},
		{name: "force-unlock without a fence", goesOn: false, prepare: prepareUnfencedRelease},
		{name: "force-unlock with a fence", goesOn: false, prepare: prepareFencedRelease},
	}
}

func prepareEmptyRelease(t *testing.T, w ChangeHoldWorld) (string, func() error) {
	t.Helper()

	ns, ws := holdWorkspace(t, w)
	locked := lockTestWorkspace(t, w.Workspaces, ns, ws, "alice")
	released := forcedRelease(locked, now().Add(2*time.Hour))
	entry := releaseEntry(ns.Name)
	entry.Reason = ""

	return ws.ID.String(), func() error {
		err := w.Workspaces.SaveWorkspaceRecording(t.Context(), released, ns.Fence(), entry)

		return checkRefusedRelease(t, w, locked, err)
	}
}

func prepareUnfencedRelease(t *testing.T, w ChangeHoldWorld) (string, func() error) {
	t.Helper()

	ns, ws := holdWorkspace(t, w)
	locked := lockTestWorkspace(t, w.Workspaces, ns, ws, "alice")
	on := turnOnSwitches(t, w.Workspaces, ns, locked, namespace.Overrides{Forced: true, Unlocked: false})
	released := forcedRelease(on, now().Add(2*time.Hour))
	entry := releaseEntry(ns.Name)
	entry.Reason = "   "

	return ws.ID.String(), func() error {
		err := w.Workspaces.ReleaseUnfenced(t.Context(), released, ns.Fence(), entry)

		return checkRefusedRelease(t, w, on, err)
	}
}

func prepareFencedRelease(t *testing.T, w ChangeHoldWorld) (string, func() error) {
	t.Helper()

	ns := newWorkspaceNamespace(t, w.Workspaces, "acme")
	locked, cur := lockedWithState(t, w.Workspaces, ns)
	released := forcedRelease(locked, now().Add(2*time.Hour))
	fence := newFenceVersion(t, locked, 2, released.UpdatedAt)
	stageFence(t, w.Workspaces, ns, fence)
	entry := releaseEntry(ns.Name)
	entry.Version = "2"
	entry.Reason = ""

	return locked.ID.String(), func() error {
		err := w.Workspaces.FenceAndUnlock(t.Context(), released, fence, cur.ID, ns.Fence(), entry)
		if err != nil && currentVersionID(t, w.Workspaces, locked.ID) != cur.ID {
			t.Fatal("the refused force-unlock changed the current version")
		}

		return checkRefusedRelease(t, w, locked, err)
	}
}

func checkRefusedRelease(t *testing.T, w ChangeHoldWorld, before workspace.Workspace, err error) error {
	t.Helper()

	if err == nil {
		return nil
	}

	after, readErr := w.Workspaces.GetWorkspaceByID(t.Context(), before.ID)
	if readErr != nil || after.Lock != before.Lock || after.Revision != before.Revision ||
		after.LastRelease != before.LastRelease {
		t.Fatalf("the refused force-unlock changed the lock or the revision: %v", readErr)
	}

	entries := listReleaseEntries(t, w.Workspaces, before.Ref.Namespace)
	for i := range entries {
		if entries[i].Action == "unit:write-forced" {
			t.Fatal("the refused force-unlock recorded a release")
		}
	}

	return err
}

// A repeat can succeed without a write. An open hold must still stop it.
func testHeldRepeat(t *testing.T, w ChangeHoldWorld) {
	t.Helper()

	ns, ws := holdWorkspace(t, w)
	svc := serviceOver(t, w.Workspaces)
	if _, err := svc.LockWithID(t.Context(), ws.ID, "alice", "apply", "lock-first"); err != nil {
		t.Fatalf("lock: %v", err)
	}

	entry := releaseEntry(ns.Name)
	entry.Reason = ""
	allow := namespace.Overrides{Forced: false, Unlocked: false}
	force := func() error {
		_, _, err := svc.ForceUnlock(t.Context(), ws.ID, "admin", allow, nil, entry)

		return err
	}

	if err := force(); err != nil {
		t.Fatalf("force-unlock: %v", err)
	}

	w.Exec(t, OpenHoldStatement(ws.ID.String()))
	if err := force(); !errors.Is(err, changehold.ErrHeld) {
		t.Fatalf("repeat = %v, want changehold.ErrHeld", err)
	}
	entry.Reason = "checked the remote state"
	if err := force(); !errors.Is(err, changehold.ErrHeld) {
		t.Fatalf("reasoned repeat = %v, want changehold.ErrHeld", err)
	}
}

// testHeldFenceCleanup hides the optional early check, so the service
// stages a fence before the transaction sees the open hold.
func testHeldFenceCleanup(t *testing.T, w ChangeHoldWorld) {
	t.Helper()

	ns, ws := holdWorkspace(t, w)
	svc := serviceOver(t, struct{ WorkspaceStore }{w.Workspaces})
	if _, err := svc.LockWithID(t.Context(), ws.ID, "alice", "apply", "lock-first"); err != nil {
		t.Fatalf("lock: %v", err)
	}

	cur := pushThrough(t, svc, ws.ID, 1, `{"version":4,"serial":1,"lineage":"l1","resources":[]}`)
	w.Exec(t, OpenHoldStatement(ws.ID.String()))
	entry := releaseEntry(ns.Name)
	entry.Reason = ""
	allow := namespace.Overrides{Forced: false, Unlocked: false}

	_, _, err := svc.ForceUnlock(t.Context(), ws.ID, "admin", allow, nil, entry)
	if !errors.Is(err, changehold.ErrHeld) || !errors.Is(err, workspace.ErrLocked) {
		t.Fatalf("force-unlock = %v, want the lock and hold errors", err)
	}

	assertPendingCount(t, w.Workspaces, ws.ID, 0)
	if currentVersionID(t, w.Workspaces, ws.ID) != cur.ID {
		t.Fatal("the refused force-unlock changed the current version")
	}
}

// testHeldFenceWithoutLock protects the commit boundary. A staged fence
// on a held workspace is not permission to publish it. The ordinary
// force-unlock still needs a lock, even with a reason.
func testHeldFenceWithoutLock(t *testing.T, w ChangeHoldWorld) {
	t.Helper()

	ctx := t.Context()
	ns, ws := holdWorkspace(t, w)
	svc := serviceOver(t, w.Workspaces)
	if _, err := svc.LockWithID(ctx, ws.ID, "alice", "apply", "lock-first"); err != nil {
		t.Fatalf("lock: %v", err)
	}

	cur := pushThrough(t, svc, ws.ID, 1, `{"version":4,"serial":1,"lineage":"l1","resources":[]}`)
	free, err := svc.UnlockLock(ctx, ws.ID, "lock-first", "alice")
	if err != nil {
		t.Fatalf("ordinary unlock: %v", err)
	}

	w.Exec(t, OpenHoldStatement(ws.ID.String()))
	fence := newFenceVersion(t, free, 2, now().Add(2*time.Hour))
	stageFence(t, w.Workspaces, ns, fence)
	assertPendingCount(t, w.Workspaces, ws.ID, 1)

	released := releasedWorkspace(free, fence.FinalizedAt)
	err = w.Workspaces.FenceAndUnlock(ctx, released, fence, cur.ID, ns.Fence(), releaseEntry(ns.Name))
	if !errors.Is(err, workspace.ErrNotLocked) {
		t.Fatalf("ordinary fence without a lock = %v, want ErrNotLocked", err)
	}

	after, err := w.Workspaces.GetWorkspaceByID(ctx, ws.ID)
	if err != nil {
		t.Fatalf("read the workspace: %v", err)
	}
	assertWorkspace(t, after, free)
	assertPendingCount(t, w.Workspaces, ws.ID, 1)
	if currentVersionID(t, w.Workspaces, ws.ID) != cur.ID {
		t.Fatal("the ordinary force-unlock published a fence without a lock")
	}
	if err := saveWithLock(t, w, ns, after, "lock-new"); !errors.Is(err, changehold.ErrHeld) {
		t.Fatalf("lock after the refused fence = %v, want the open hold", err)
	}
}
