package storetest

import (
	"context"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type unfencedAdapter interface {
	holdCommitStore
	ChangeAuditFaultForTest(t *testing.T) func()
	CommitEncryptedForTest(
		ctx context.Context,
		in *changehold.Release,
		before workspace.Workspace,
		expected workspace.StateVersionID,
	) error
	HoldCommitFaultForTest(t *testing.T) func()
	CommitWithoutStateForTest(ctx context.Context, in *changehold.Release, before workspace.Workspace) error
}

func testReleaseWithoutState(t *testing.T, newWorld ChangeHoldFactory) {
	t.Helper()
	for _, tc := range []struct {
		name  string
		check func(*testing.T, unfencedAdapter, *holdCommit)
	}{
		{"held lock", checkNoStateCommit},
		{"unlocked", checkNoStateCommit},
		{"state appeared", checkStateAppeared},
	} {
		t.Run("no state release/"+tc.name, func(t *testing.T) {
			t.Parallel()
			world := newWorld(t)
			ns, ws := holdWorkspace(t, world)
			locked := lockTestWorkspace(t, world.Workspaces, ns, ws, "ops")
			if tc.name == "unlocked" {
				prior := forcedRelease(locked, locked.Lock.LockedAt)
				if err := world.Workspaces.SaveWorkspace(t.Context(), prior, ns.Fence()); err != nil {
					t.Fatal(err)
				}
			}
			unfencedHold(t, world, ws, tc.check)
		})
	}
}

func unfencedHold(
	t *testing.T,
	w ChangeHoldWorld,
	ws workspace.Workspace,
	check func(*testing.T, unfencedAdapter, *holdCommit),
) {
	t.Helper()
	s, ok := w.Workspaces.(unfencedAdapter)
	if !ok {
		t.Fatalf("missing unfenced adapter on %T", w.Workspaces)
	}

	ns, err := s.GetNamespace(t.Context(), ws.Ref.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.GetWorkspaceByID(t.Context(), ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	w.Exec(t, openHoldOfJob(ws.ID.String(), "job-ops"))
	w.Exec(
		t,
		"UPDATE change_holds SET namespace_id = (SELECT id FROM namespaces WHERE name = 'acme'), tool = 'opentofu'",
	)
	var in holdCommit
	in.Before = before
	in.Release.Unit = releaseTarget(t, before.Ref, before.ID, workspace.InventoryTool)
	in.Release.Fence = ns.Fence()
	in.Release.Principal.Kind, in.Release.Principal.Subject = identity.KindPerson, "admin"
	in.Release.By.Channel = audit.ChannelAPI
	in.Release.Request = changehold.ReleaseRequest{Jobs: []string{"job-ops"}, Reason: releaseReason}

	check(t, s, &in)
}

func checkNoStateCommit(t *testing.T, s unfencedAdapter, in *holdCommit) {
	t.Helper()
	commit := func(c *holdCommit) error { return s.CommitWithoutStateForTest(t.Context(), &c.Release, c.Before) }
	disarm := s.HoldCommitFaultForTest(t)
	err := commit(in)
	disarm()
	if err == nil || !strings.Contains(err.Error(), "injected fault") {
		t.Fatalf("audit append: %v", err)
	}
	assertReadsBack(t, s, in.Before)
	checkHoldCount(t, s, in, 1)
	ns := in.Before.Ref.Namespace
	if entries := listReleaseEntries(t, s, ns); len(entries) != 0 {
		t.Fatal("release entry survived rollback")
	}

	raceHoldCommit(t, in, commit)
	checkHoldCount(t, s, in, 0)
	checkReleaseEntry(t, s, ns, in.Before, "")
	want := in.Before
	if want.Lock.Locked() {
		want = forcedRelease(in.Before, listReleaseEntries(t, s, ns)[0].At)
	}
	assertReadsBack(t, s, want)
	if _, readErr := s.CurrentStateVersion(t.Context(), want.ID); !errors.Is(readErr, workspace.ErrNoState) {
		t.Fatalf("current version after release: %v", readErr)
	}
	list, total, err := s.ListStateVersions(t.Context(), want.ID, workspace.Page{Limit: 1, Offset: 0})
	if err != nil || len(list) != 0 || total != 0 {
		t.Fatalf("state history after release: %d, %v", total, err)
	}
}

func checkStateAppeared(t *testing.T, s unfencedAdapter, in *holdCommit) {
	t.Helper()
	before := in.Before
	if _, err := s.CurrentStateVersion(t.Context(), before.ID); !errors.Is(err, workspace.ErrNoState) {
		t.Fatalf("initial version: %v", err)
	}
	ns, err := s.GetNamespace(t.Context(), before.Ref.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	pending := createPendingVersion(
		t,
		s,
		ns,
		newPendingVersion(t, before, before.Lock.ID, stateInput("lin-a", "one", 1)),
	)
	sv := finalizedVersion(pending, before.UpdatedAt, "one")
	if finalErr := finalizeRecorded(t, s, ns.Fence(), sv); finalErr != nil {
		t.Fatal(finalErr)
	}
	assertReadsBack(t, s, before)
	err = s.CommitWithoutStateForTest(t.Context(), &in.Release, before)
	if !errors.Is(err, workspace.ErrConcurrentModification) {
		t.Fatalf("release after first publication: %v", err)
	}
	assertReadsBack(t, s, before)
	checkHoldCount(t, s, in, 1)
	if currentVersionID(t, s, before.ID) != sv.ID {
		t.Fatal("lost first state")
	}
}
