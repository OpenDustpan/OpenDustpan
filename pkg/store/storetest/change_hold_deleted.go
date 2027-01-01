package storetest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

type deletedHoldAdapter interface {
	WorkspaceStore
	changehold.UnitReader
	CommitDeletedForTest(ctx context.Context, in *changehold.Release, owner namespace.ID, deletedAt time.Time) error
	HoldCommitFaultForTest(t *testing.T) func()
}

type deletedHold struct {
	store   deletedHoldAdapter
	request changehold.Release
	owner   namespace.ID
	deleted time.Time
}

func (c *deletedHold) commit(ctx context.Context) error {
	return c.store.CommitDeletedForTest(ctx, &c.request, c.owner, c.deleted)
}

func deletedRelease(
	t *testing.T,
	w ChangeHoldRestoreWorld,
	ns namespace.Namespace,
	gone workspace.Workspace,
) *deletedHold {
	t.Helper()
	s, ok := w.Workspaces.(deletedHoldAdapter)
	if !ok {
		t.Fatal("no deleted release adapter")
	}
	d, err := s.GetDeletedUnit(t.Context(), ns.Name, workspace.InventoryTool, gone.ID.String())
	if err != nil {
		t.Fatal(err)
	}
	var in changehold.Release
	in.Unit = releaseTarget(t, gone.Ref, gone.ID, workspace.InventoryTool)
	in.Fence = ns.Fence()
	in.Principal.Kind, in.Principal.Subject = identity.KindPerson, "admin"
	in.By.Channel = audit.ChannelAPI
	in.Request = changehold.ReleaseRequest{Jobs: []string{"job-1"}, Reason: releaseReason}

	return &deletedHold{store: s, request: in, owner: ns.ID, deleted: d.DeletedAt}
}

func testReleaseDeletedWorkspace(t *testing.T, src, dst ChangeHoldRestoreWorld) {
	t.Helper()
	original := newWorkspaceNamespace(t, src.Workspaces, "acme")
	gone := deleteTestWorkspace(t, src.Workspaces, original)
	files, sum, descs := PortableFiles(t, src.Store)
	dst.Exec(t, restoreHoldRow(gone.ID.String(), "job-1", holdIsOpen))
	_, err := dst.Store.StagePortable(
		t.Context(),
		PortableOpener(files),
		backup.WantOf(sum),
		descs,
		StageAs(t, dst.Store),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err = dst.Store.ApplyStaging(t.Context()); err != nil {
		t.Fatal(err)
	}
	ns, err := dst.Workspaces.GetNamespace(t.Context(), original.Name)
	if err != nil {
		t.Fatal(err)
	}
	c := deletedRelease(t, dst, ns, gone)
	checkDeletedRefusals(t, dst, c)
	checkDeletedRollback(t, dst, c)
	raceDeletedRelease(t, ns, gone, c)

	// A stale authorization must not release a new hold on the now-live ID.
	dst.Exec(t, openHoldOfJob(gone.ID.String(), "job-1"))
	dst.Exec(
		t,
		"UPDATE change_holds SET namespace_id=(SELECT id FROM namespaces WHERE name='acme'), tool='opentofu' WHERE phase=0",
	)
	if err = c.commit(t.Context()); !errors.Is(err, workspace.ErrNotFound) {
		t.Fatalf("stale tombstone after restore: %v", err)
	}
	got, err := c.store.OpenUnitHolds(t.Context(), ns.Name.String(), []string{gone.ID.String()})
	if err != nil || len(got) != 1 {
		t.Fatalf("live hold changed: %+v %v", got, err)
	}
}

func checkDeletedRefusals(t *testing.T, dst ChangeHoldRestoreWorld, c *deletedHold) {
	t.Helper()
	for _, tc := range []struct {
		name   string
		change func(*deletedHold)
		want   error
	}{
		{"stale fence", func(x *deletedHold) { x.request.Fence.FailoverVersion++ }, namespace.ErrFenced},
		{"other owner", func(x *deletedHold) { x.owner = namespace.NewID() }, workspace.ErrNotFound},
		{"other deletion", func(x *deletedHold) { x.deleted = x.deleted.Add(time.Second) }, workspace.ErrNotFound},
		{"other job", func(x *deletedHold) { x.request.Request.Jobs = []string{"job-other"} }, changehold.ErrChanged},
		{"missing actor", func(x *deletedHold) { x.request.Principal.Subject = "" }, identity.ErrUnauthenticated},
	} {
		x := *c
		tc.change(&x)
		if err := x.commit(t.Context()); !errors.Is(err, tc.want) {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}
	dst.Exec(t, "UPDATE change_holds SET namespace_id='ns-other'")
	if err := c.commit(t.Context()); !errors.Is(err, changehold.ErrChanged) {
		t.Fatalf("foreign holds: %v", err)
	}
	dst.Exec(t, "UPDATE change_holds SET namespace_id=(SELECT id FROM namespaces WHERE name='acme')")
	dst.Exec(t, "UPDATE workspaces SET lock_holder='unknown'")
	if err := c.commit(t.Context()); !errors.Is(err, changehold.ErrInUse) {
		t.Fatalf("damaged lock: %v", err)
	}
	dst.Exec(t, "UPDATE workspaces SET lock_holder=''")
}

func checkDeletedRollback(t *testing.T, dst ChangeHoldRestoreWorld, c *deletedHold) {
	t.Helper()
	count := len(listReleaseEntries(t, c.store, c.request.Fence.Namespace))
	disarm := c.store.HoldCommitFaultForTest(t)
	err := c.commit(t.Context())
	disarm()
	if err == nil || !strings.Contains(err.Error(), "injected fault") {
		t.Fatalf("audit append: %v", err)
	}
	if got := dst.Holds(t); len(got) != 1 || got[0].EndKind != "" {
		t.Fatalf("hold ended on rollback: %+v", got)
	}
	if len(listReleaseEntries(t, c.store, c.request.Fence.Namespace)) != count {
		t.Fatal("audit changed on rollback")
	}
}

func raceDeletedRelease(t *testing.T, ns namespace.Namespace, gone workspace.Workspace, c *deletedHold) {
	t.Helper()
	ctx := t.Context()
	restore := func() error {
		_, err := c.store.RestoreWorkspace(ctx, gone.ID, "", ns.Fence(), lifecycleEntry(ns.Name, "unit:restore"))
		return err
	}
	if err := restore(); !errors.Is(err, changehold.ErrHeld) {
		t.Fatalf("undelete before release: %v", err)
	}
	start := make(chan struct{})
	done := make(chan error, 1)
	go func() { <-start; done <- restore() }()
	close(start)
	commitErr := c.commit(ctx)
	restoreErr := <-done
	if commitErr != nil {
		t.Fatalf("release: %v", commitErr)
	}
	if errors.Is(restoreErr, changehold.ErrHeld) {
		restoreErr = restore()
	}
	if restoreErr != nil {
		t.Fatalf("undelete after release: %v", restoreErr)
	}
	got, err := c.store.GetWorkspace(ctx, gone.Ref)
	if err != nil || got.ID != gone.ID {
		t.Fatalf("restored ID: %v, %v", got.ID, err)
	}
	checkDeletedAudit(t, c, ns.Name)
}

func checkDeletedAudit(t *testing.T, c *deletedHold, ns namespace.Name) {
	t.Helper()
	count := 0
	entries := listReleaseEntries(t, c.store, ns)
	for i := range entries {
		e := &entries[i]
		if e.Action == string(identity.ActionUnitWriteForced) {
			count++
			if e.Subject != "admin" || e.ObjectID != c.request.Unit.UnitID() || e.Reason != releaseReason ||
				e.Version != "" {
				t.Fatalf("release audit: %+v", e)
			}
		}
	}
	if count != 1 {
		t.Fatalf("got %d releases", count)
	}
}

func testDeletedWorkspaceState(t *testing.T, w ChangeHoldRestoreWorld) {
	t.Helper()
	ns := newWorkspaceNamespace(t, w.Workspaces, "acme")
	ws, current := lockedWithState(t, w.Workspaces, ns)
	unlockTestWorkspace(t, w.Workspaces, ns, ws.Ref)
	err := workspacetest.ForceDelete(t.Context(), w.Workspaces, ws.Ref, ns.Fence(), inventory.Deletion{
		Entry: workspaceDeleteEntry(ns.Name), PurgeAfter: purgeAt(),
	})
	if err != nil {
		t.Fatal(err)
	}
	w.Exec(t, restoreHoldRow(ws.ID.String(), "job-1", holdIsOpen))
	w.Exec(t, "UPDATE change_holds SET namespace_id=(SELECT id FROM namespaces WHERE name='acme')")
	c := deletedRelease(t, w, ns, ws)
	if err = c.commit(t.Context()); !errors.Is(err, workspace.ErrNotFound) {
		t.Fatalf("plaintext deleted workspace released without a fence: %v", err)
	}
	checkDeletedOverride(t, w, c, ws, current.ID)
}

func checkDeletedOverride(
	t *testing.T,
	w ChangeHoldRestoreWorld,
	c *deletedHold,
	ws workspace.Workspace,
	parent workspace.StateVersionID,
) {
	t.Helper()
	ctx := t.Context()
	check := func(stmt string, want error) {
		t.Helper()
		w.Exec(t, stmt)
		if err := c.commit(ctx); !errors.Is(err, want) {
			t.Fatalf("%s: got %v, want %v", stmt, err, want)
		}
	}
	check("UPDATE state_versions SET client_encrypted=NULL", workspace.ErrStateBitUnknown)
	check("UPDATE state_versions SET client_encrypted=TRUE", workspace.ErrClientEncrypted)
	check("UPDATE namespaces SET allow_forced_writes=TRUE", workspace.ErrClientEncrypted)
	w.Exec(t, "UPDATE namespaces SET allow_forced_writes=FALSE")
	check("UPDATE workspaces SET allow_forced_writes=TRUE", workspace.ErrClientEncrypted)
	w.Exec(t, "UPDATE namespaces SET allow_forced_writes=TRUE")
	check("UPDATE workspaces SET lock_holder='other'", changehold.ErrInUse)
	w.Exec(t, "UPDATE workspaces SET lock_holder=''")
	c.request.Principal.TokenID = "trusted-token"
	checkDeletedRollback(t, w, c)
	count := len(listReleaseEntries(t, c.store, ws.Ref.Namespace))
	if err := c.commit(ctx); err != nil {
		t.Fatal(err)
	}
	entries := listReleaseEntries(t, c.store, ws.Ref.Namespace)
	if len(entries) != count+2 || entries[0].Kind != audit.KindChange || entries[1].Kind != audit.KindOverride {
		t.Fatal("missing override and change")
	}
	var in holdCommit
	in.Before = ws
	checkOverrideActor(t, &in, entries[:2])
	if _, err := c.store.GetWorkspaceByID(ctx, ws.ID); !errors.Is(err, workspace.ErrNotFound) {
		t.Fatalf("workspace became live: %v", err)
	}
	cur, err := c.store.CurrentStateVersion(ctx, ws.ID)
	if err != nil || cur.ID != parent || !cur.ClientEncrypted.Encrypted() {
		t.Fatalf("override changed state: %v", err)
	}
}
