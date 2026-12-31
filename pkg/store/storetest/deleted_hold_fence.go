package storetest

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

type deletedFenceCase struct {
	world   ChangeHoldWorld
	service *workspace.Service
	release *changeholdsvc.DeletedService
	req     changehold.Release
	parent  workspace.StateVersion
	ws      workspace.Workspace
	hook    *deletedFenceBlob
}

type deletedFenceBlob struct {
	blob.Store

	afterPut func()
}

func (b *deletedFenceBlob) Put(ctx context.Context, key blob.Key, r io.Reader) error {
	err := b.Store.Put(ctx, key, r)
	if err == nil && b.afterPut != nil {
		b.afterPut()
	}
	return err
}

func newDeletedFenceCase(t *testing.T, w ChangeHoldWorld) *deletedFenceCase {
	t.Helper()
	ctx := t.Context()
	s, ok := w.Workspaces.(deletedServiceStore)
	if !ok {
		t.Fatal("missing deleted service")
	}
	var c deletedFenceCase
	c.world = w
	cfg := workspaceConfigOver(t, w.Workspaces)
	c.hook = &deletedFenceBlob{Store: cfg.Blobs, afterPut: nil}
	cfg.Blobs = c.hook
	service, err := workspace.NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c.service = service
	ns, ws := holdWorkspace(t, w)
	c.ws = ws
	if _, err = service.Lock(ctx, ws.ID, "alice", "apply"); err != nil {
		t.Fatal(err)
	}
	c.parent = pushThrough(t, service, ws.ID, 1, `{"version":4,"lineage":"l1","serial":1,"marker":"original"}`)
	if _, err = service.Unlock(ctx, ws.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	err = workspacetest.ForceDelete(
		ctx,
		w.Workspaces,
		ws.Ref,
		ns.Fence(),
		inventory.Deletion{Entry: workspaceDeleteEntry(ns.Name), PurgeAfter: purgeAt()},
	)
	if err != nil {
		t.Fatal(err)
	}
	w.Exec(t, openHoldOfJob(ws.ID.String(), lostJob))
	w.Exec(t, "UPDATE change_holds SET namespace_id=(SELECT id FROM namespaces WHERE name='acme'),tool='opentofu'")
	c.req.Unit = releaseTarget(t, ws.Ref, ws.ID, workspace.InventoryTool)
	c.req.Fence = ns.Fence()
	c.req.By.Channel = audit.ChannelAPI
	c.req.Principal.Kind, c.req.Principal.Subject, c.req.Principal.Admin = identity.KindPerson, "admin", true
	c.req.Request = changehold.ReleaseRequest{Jobs: []string{lostJob}, Reason: releaseReason}
	c.release = changeholdsvc.NewDeletedReleaseService(changeholdsvc.ReleaseGuard{Authorizer: identity.AdminOnly{}, Audit: s}, s).
		WithWorkspaceState(cfg)
	return &c
}

func (c *deletedFenceCase) assertStillDeleted(t *testing.T) {
	t.Helper()
	s := c.world.Workspaces
	if _, err := s.GetUnit(t.Context(), c.ws.ID.String()); !errors.Is(err, inventory.ErrUnitNotFound) {
		t.Fatalf("inventory resurrected: %v", err)
	}
	if _, err := s.GetWorkspaceByID(t.Context(), c.ws.ID); !errors.Is(err, workspace.ErrNotFound) {
		t.Fatalf("workspace resurrected: %v", err)
	}
	_, err := s.GetDeletedUnit(
		t.Context(),
		c.ws.Ref.Namespace,
		workspace.InventoryTool,
		c.ws.ID.String(),
	)
	if err != nil {
		t.Fatal(err)
	}
}

func testDeletedFenceRollback(t *testing.T, w ChangeHoldWorld) {
	t.Helper()
	c := newDeletedFenceCase(t, w)
	adapter, ok := w.Workspaces.(deletedHoldAdapter)
	if !ok {
		t.Fatal("missing fault injection")
	}
	count := len(listReleaseEntries(t, w.Workspaces, c.ws.Ref.Namespace))
	disarm := adapter.HoldCommitFaultForTest(t)
	err := c.release.Release(t.Context(), &c.req)
	disarm()
	if err == nil || !strings.Contains(err.Error(), "injected fault") {
		t.Fatalf("missing audit failure: %v", err)
	}
	if len(listReleaseEntries(t, w.Workspaces, c.ws.Ref.Namespace)) != count {
		t.Fatal("audit changed on rollback")
	}
	c.checkOriginal(t)
	if retryErr := c.release.Release(t.Context(), &c.req); retryErr != nil {
		t.Fatalf("retry after rollback: %v", retryErr)
	}
	c.assertStillDeleted(t)
}

func (c *deletedFenceCase) checkOriginal(t *testing.T) {
	t.Helper()
	c.assertStillDeleted(t)
	c.checkFinal(t, c.parent.ID)
	current, err := c.world.Workspaces.CurrentStateVersion(t.Context(), c.ws.ID)
	if err != nil || current.ID != c.parent.ID {
		t.Fatalf("lost original version: %v", err)
	}
	_, err = c.world.Workspaces.RestoreWorkspace(
		t.Context(),
		c.ws.ID,
		"",
		c.req.Fence,
		lifecycleEntry(c.ws.Ref.Namespace, "unit:restore"),
	)
	if !errors.Is(err, changehold.ErrHeld) {
		t.Fatalf("lost hold: %v", err)
	}
}

func testDeletedFenceRelease(t *testing.T, w ChangeHoldWorld) {
	t.Helper()
	c := newDeletedFenceCase(t, w)
	c.refuseConsumers(t)
	ctx := t.Context()
	if err := c.release.Release(ctx, &c.req); err != nil {
		t.Fatal(err)
	}
	c.assertStillDeleted(t)
	next, err := w.Workspaces.CurrentStateVersion(ctx, c.ws.ID)
	if err != nil || next.ID == c.parent.ID || next.Lineage == c.parent.Lineage || next.Serial != c.parent.Serial+1 ||
		next.FenceBy != "admin" ||
		!next.Sealed {
		t.Fatalf("missing lineage fence: %v", err)
	}
	c.checkFinal(t, next.ID)
	if err = c.release.Release(ctx, &c.req); !errors.Is(err, changehold.ErrNone) {
		t.Fatalf("repeat release: %v", err)
	}
	_, err = w.Workspaces.RestoreWorkspace(
		ctx,
		c.ws.ID,
		"",
		c.req.Fence,
		lifecycleEntry(c.ws.Ref.Namespace, "unit:restore"),
	)
	if err != nil {
		t.Fatal(err)
	}
	checkSealedHoldState(t, c.service, c.parent)
	checkSealedHoldState(t, c.service, next)
}

func (c *deletedFenceCase) refuseConsumers(t *testing.T) {
	t.Helper()
	waiting := storedJob{id: "job-waiting", state: "awaiting-state", changes: false, elsewhere: false}
	c.world.Exec(t, waiting.statement(c.ws))
	c.checkBusy(t)
	c.world.Exec(t, "DELETE FROM jobs WHERE id='job-waiting'")
	c.world.Exec(
		t,
		`INSERT INTO triggers(namespace_id,id,unit_tool,unit_id,kind,preset,cron,source_namespace,source_tool,source_unit_id,paths,enabled,last_saver_subject,last_saver_id,created_at_ms,updated_at_ms)
 SELECT n.id,'trg-follow','opentofu','ws-other','follows','','',n.name,'opentofu',w.id,'[]',1,'admin','p-saver',1,1 FROM workspaces w JOIN namespaces n ON n.name=w.namespace`,
	)
	c.checkBusy(t)
	c.world.Exec(t, "DELETE FROM triggers WHERE id='trg-follow'")
	// A new consumer after staging must still abort the release. A definite
	// refusal discards the staged row so the next attempt can proceed.
	c.hook.afterPut = func() {
		c.world.Exec(
			t,
			`INSERT INTO follows_deliveries(namespace_id,trigger_id,source_unit_id,version_id,target_unit_id,run_as_id,outcome,reason,limit_name,limit_value,job_id,started_by,newer_version_id,published_at_ms,ended_at_ms,attempt_count,next_attempt_ms,claim_id,outage_since_ms,notified_at_ms)
 SELECT n.id,'trg-follow',w.id,w.current_state_version_id,'ws-other','p-saver','pending','','',0,'','','',1,0,1,1,'',0,0 FROM workspaces w JOIN namespaces n ON n.name=w.namespace`,
		)
	}
	c.checkBusy(t)
	c.hook.afterPut = nil
	c.world.Exec(t, "DELETE FROM follows_deliveries WHERE trigger_id='trg-follow'")
}

func (c *deletedFenceCase) checkBusy(t *testing.T) {
	t.Helper()
	if err := c.release.Release(t.Context(), &c.req); !errors.Is(err, changehold.ErrInUse) {
		t.Fatalf("consumer not refused: %v", err)
	}
	c.checkOriginal(t)
}

func (c *deletedFenceCase) checkFinal(t *testing.T, expected workspace.StateVersionID) {
	t.Helper()
	reader, ok := c.world.Workspaces.(interface {
		DeletedFinalForTest(ctx context.Context, ns namespace.Name, id string) (job.FinalVersion, bool, error)
	})
	if !ok {
		t.Fatal("missing final version reader")
	}
	v, found, err := reader.DeletedFinalForTest(t.Context(), c.ws.Ref.Namespace, c.ws.ID.String())
	if err != nil || !found || v.VersionID != expected.String() {
		t.Fatalf("final version %v, found %t, %v", v, found, err)
	}
}

func testDeletedFenceRaces(t *testing.T, w ChangeHoldWorld) {
	t.Helper()
	c := newDeletedFenceCase(t, w)
	c.hook.afterPut = func() { w.Exec(t, "UPDATE workspaces SET lock_holder='other'") }
	c.checkBusy(t)
	w.Exec(t, "UPDATE workspaces SET lock_holder=''")
	c.hook.afterPut = func() { w.Exec(t, liveHoldStatements(c.ws.ID.String(), lostJob, w.EmptyBytes, 7)[0]) }
	c.checkBusy(t)
	w.Exec(t, "DELETE FROM durable_operations WHERE id='op-lost'")
	c.hook.afterPut = func() {
		w.Exec(t, "UPDATE workspaces SET deleted_at_ms=deleted_at_ms+1")
		w.Exec(t, "UPDATE inventory_deleted SET deleted_at_ms=deleted_at_ms+1")
	}
	if err := c.release.Release(t.Context(), &c.req); !errors.Is(err, workspace.ErrNotFound) {
		t.Fatalf("replacement tombstone: %v", err)
	}
	c.checkOriginal(t)
}
