package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type previewDeletedStore interface {
	deletedServiceStore
	changeholdsvc.DeletedPreviewStore
	changeholdsvc.PreviewStore
}

type deletedPreviewAuth struct {
	identity.AdminOnly

	deny  identity.Action
	after func()
}

func (a deletedPreviewAuth) Authorize(
	ctx context.Context,
	p identity.Principal,
	action identity.Action,
	object identity.Object,
) error {
	if action == a.deny {
		return identity.ErrDenied
	}
	if err := a.AdminOnly.Authorize(ctx, p, action, object); err != nil {
		return err
	}
	if action == identity.ActionUnitWriteForced && a.after != nil {
		a.after()
	}
	return nil
}

type deletedPreviewCase struct {
	s       previewDeletedStore
	in      changehold.Release
	owner   namespace.ID
	deleted time.Time
	restore func()
	reuse   func()
}

func testDeletedPreviews(t *testing.T, newWorld ChangeHoldFactory) {
	t.Helper()
	for _, tool := range []string{stack.InventoryTool, workspace.InventoryTool} {
		t.Run("deleted preview/"+tool, func(t *testing.T) {
			t.Parallel()
			c := newDeletedPreview(t, newWorld(t), tool)
			c.checkAccess(t)
			c.checkSnapshot(t)
			c.reuse()
			c.miss(t)
		})
		t.Run("deleted preview/undelete "+tool, func(t *testing.T) {
			t.Parallel()
			c := newDeletedPreview(t, newWorld(t), tool)
			// A release and undelete win after the forced-write decision, before
			// the SELECT. A new live hold on the same ID must never reach this read.
			auth := deletedPreviewAuth{AdminOnly: identity.AdminOnly{}, deny: "", after: c.restore}
			rows, err := c.service(auth).Preview(t.Context(), c.owner, c.deleted, &c.in)
			if !errors.Is(err, inventory.ErrUnitNotFound) || rows != nil {
				t.Fatalf("undeleted preview: %v, %v", rows, err)
			}
			guard := changeholdsvc.ReleaseGuard{Authorizer: identity.AdminOnly{}, Audit: c.s}
			live, err := guard.Preview(t.Context(), c.s, c.owner, &c.in)
			if err != nil || len(live) != 1 || live[0].Job != "job-live" {
				t.Fatalf("missing live control: %v, %v", live, err)
			}
		})
	}
}

func newDeletedPreview(t *testing.T, w ChangeHoldWorld, tool string) *deletedPreviewCase {
	t.Helper()
	ctx := t.Context()
	s, ok := w.Workspaces.(previewDeletedStore)
	if !ok {
		t.Fatal("missing deleted preview adapter")
	}
	var c deletedPreviewCase
	c.s = s
	var release *changeholdsvc.DeletedService
	var restore func() error
	if tool == stack.InventoryTool {
		x := newDeletedStackRelease(t, w)
		c.in = x.request
		c.in.Principal.Admin = true
		release = c.service(identity.AdminOnly{})
		c.reuse = func() { checkReusedStack(t, x) }
		restore = func() error {
			_, err := w.Updates.RestoreStack(
				ctx,
				x.gone.ID,
				"",
				c.in.Fence,
				lifecycleEntry(c.in.Fence.Namespace, "unit:restore"),
			)
			return err
		}
	} else {
		x := newDeletedFenceCase(t, w)
		c.in = x.req
		release = x.release
		c.reuse = func() { reuseDeletedPreviewWorkspace(ctx, t, w.Workspaces, x.ws.Ref) }
		restore = func() error {
			_, err := w.Workspaces.RestoreWorkspace(
				ctx,
				x.ws.ID,
				"",
				c.in.Fence,
				lifecycleEntry(c.in.Fence.Namespace, "unit:restore"),
			)
			return err
		}
	}
	ns, err := s.GetNamespace(ctx, c.in.Fence.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.GetDeletedUnit(ctx, ns.Name, tool, c.in.Unit.UnitID())
	if err != nil {
		t.Fatal(err)
	}
	c.owner, c.deleted = ns.ID, d.DeletedAt
	c.restore = func() {
		if releaseErr := release.Release(ctx, &c.in); releaseErr != nil {
			t.Fatal(releaseErr)
		}
		empty, emptyErr := c.service(identity.AdminOnly{}).Preview(ctx, c.owner, c.deleted, &c.in)
		if emptyErr != nil || empty == nil || len(empty) != 0 {
			t.Fatalf("empty preview: %v, %v", empty, emptyErr)
		}
		if restoreErr := restore(); restoreErr != nil {
			t.Fatal(restoreErr)
		}
		w.Exec(t, openHoldOfJob(d.UnitID, "job-live"))
		w.Exec(
			t,
			"UPDATE change_holds SET namespace_id=(SELECT id FROM namespaces WHERE name='acme'),tool='"+tool+"' WHERE job_id='job-live'",
		)
	}
	return &c
}

func (c *deletedPreviewCase) service(auth identity.Authorizer) *changeholdsvc.DeletedService {
	return changeholdsvc.NewDeletedReleaseService(changeholdsvc.ReleaseGuard{Authorizer: auth, Audit: c.s}, c.s)
}

func (c *deletedPreviewCase) checkAccess(t *testing.T) {
	t.Helper()
	var zero changeholdsvc.DeletedPreviewTarget
	rows, err := c.s.DeletedReleaseOpenings(t.Context(), zero)
	if !errors.Is(err, identity.ErrDenied) || rows != nil {
		t.Fatal("accepted empty preview grant")
	}
	for _, a := range []identity.Action{identity.ActionNamespaceRead, identity.ActionUnitRead, identity.ActionJobRead, identity.ActionUnitWriteForced} {
		auth := deletedPreviewAuth{AdminOnly: identity.AdminOnly{}, deny: a, after: nil}
		want := inventory.ErrUnitNotFound
		if a == identity.ActionUnitWriteForced {
			want = identity.ErrDenied
		}
		got, denied := c.service(auth).Preview(t.Context(), c.owner, c.deleted, &c.in)
		if !errors.Is(denied, want) || got != nil {
			t.Fatalf("%v: %v, %v", a, got, denied)
		}
	}
}

func (c *deletedPreviewCase) checkSnapshot(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	guard := changeholdsvc.ReleaseGuard{Authorizer: identity.AdminOnly{}, Audit: c.s}
	live, err := guard.Preview(ctx, c.s, c.owner, &c.in)
	if err != nil || len(live) != 0 {
		t.Fatalf("live read of deleted target: %v, %v", live, err)
	}
	rows, err := c.service(identity.AdminOnly{}).Preview(ctx, c.owner, c.deleted, &c.in)
	if err != nil || len(rows) != 1 || rows[0].Job != lostJob || rows[0].OpenedAt.IsZero() {
		t.Fatalf("deleted preview: %v, %v", rows, err)
	}
	stale := *c
	stale.owner = namespace.NewID()
	stale.miss(t)
	stale = *c
	stale.deleted = stale.deleted.Add(time.Millisecond)
	stale.miss(t)
	stale = *c
	stale.in.Fence.FailoverVersion++
	stale.miss(t)
}

func (c *deletedPreviewCase) miss(t *testing.T) {
	t.Helper()
	rows, err := c.service(identity.AdminOnly{}).Preview(t.Context(), c.owner, c.deleted, &c.in)
	if !errors.Is(err, inventory.ErrUnitNotFound) || rows != nil {
		t.Fatalf("stale preview: %v, %v", rows, err)
	}
}

func reuseDeletedPreviewWorkspace(ctx context.Context, t *testing.T, s WorkspaceStore, ref workspace.Ref) {
	t.Helper()
	ns, err := s.GetNamespace(ctx, ref.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	replacement := newTestWorkspace(ns, ref.Name)
	if createErr := s.CreateWorkspace(ctx, replacement, ns.Fence()); createErr != nil {
		t.Fatal(createErr)
	}
}
