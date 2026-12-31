package storetest

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// Each call goes directly to the ordinary SQL commit with an already
// unlocked candidate. Only the stored workspace still names the job.
func testReasonedUnlock(t *testing.T, newWorld ChangeHoldFactory) {
	t.Helper()
	for _, path := range []string{"empty", "override", "fence"} {
		for _, tc := range []reasonedUnlockCase{
			{"held job", true, false, identity.KindPerson, changehold.ErrHeld},
			{"other lock", false, false, identity.KindPerson, nil},
			{"live claim", false, true, identity.KindPerson, changehold.ErrInUse},
			{"service", false, false, identity.KindService, changehold.ErrHeld},
		} {
			t.Run("reasoned force-unlock/"+path+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				tc.run(t, newWorld(t), path)
			})
		}
	}
}

type reasonedUnlockCase struct {
	name       string
	own, claim bool
	kind       identity.Kind
	want       error
}

func (tc reasonedUnlockCase) run(t *testing.T, w ChangeHoldWorld, path string) {
	t.Helper()
	ns, locked, commit := prepareReasonedUnlock(t, w, path)
	if tc.claim {
		insertHoldClaim(t, w, ns, locked.ID, holdClaim("clm-1", "job-other", "null_resource.a"))
	}
	job := lostJob
	if tc.own {
		job = locked.Lock.JobID
	}
	w.Exec(t, openHoldOfJob(locked.ID.String(), job))
	entry := releaseEntry(ns.Name)
	entry.ObjectID, entry.PrincipalKind = locked.ID.String(), string(tc.kind)
	err := commit(entry)
	if !errors.Is(err, tc.want) {
		t.Fatalf("reasoned force-unlock: got %v, want %v", err, tc.want)
	}
	if err != nil {
		if !errors.Is(checkRefusedRelease(t, w, locked, err), workspace.ErrLocked) {
			t.Fatalf("refusal must match ErrLocked: %v", err)
		}
		return
	}
	checkOtherLockGone(t, w, ns, locked.ID)
}

func prepareReasonedUnlock(
	t *testing.T,
	w ChangeHoldWorld,
	path string,
) (namespace.Namespace, workspace.Workspace, func(audit.Entry) error) {
	t.Helper()
	ns := newWorkspaceNamespace(t, w.Workspaces, "acme")

	if path == "fence" {
		locked, cur := lockedWithState(t, w.Workspaces, ns)
		released := forcedRelease(locked, now().Add(2*time.Hour))
		fence := newFenceVersion(t, locked, 2, released.UpdatedAt)
		stageFence(t, w.Workspaces, ns, fence)
		return ns, locked, func(entry audit.Entry) error {
			entry.Version = "2"
			err := w.Workspaces.FenceAndUnlock(t.Context(), released, fence, cur.ID, ns.Fence(), entry)
			if err != nil && currentVersionID(t, w.Workspaces, locked.ID) != cur.ID {
				t.Fatal("refusal published the staged fence")
			}
			return err
		}
	}
	ws := createTestWorkspace(t, w.Workspaces, ns, "network")
	locked := lockTestWorkspace(t, w.Workspaces, ns, ws, "ops")
	save := w.Workspaces.SaveWorkspaceRecording
	if path == "override" {
		locked = turnOnSwitches(t, w.Workspaces, ns, locked, namespace.Overrides{Forced: true, Unlocked: false})
		save = w.Workspaces.ReleaseUnfenced
	}
	released := forcedRelease(locked, now().Add(2*time.Hour))
	return ns, locked, func(entry audit.Entry) error { return save(t.Context(), released, ns.Fence(), entry) }
}

func checkOtherLockGone(t *testing.T, w ChangeHoldWorld, ns namespace.Namespace, id workspace.ID) {
	t.Helper()
	after, err := w.Workspaces.GetWorkspaceByID(t.Context(), id)
	if err != nil || after.Lock.Locked() || after.LastRelease.Kind != workspace.ReleaseForced {
		t.Fatalf("stale lock was not released: %v", err)
	}
	if err := saveWithLock(t, w, ns, after, "lock-next"); !errors.Is(err, changehold.ErrHeld) {
		t.Fatalf("next lock = %v, want the retained hold", err)
	}
}
