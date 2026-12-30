package storetest

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func testWorkspaceHoldRelease(t *testing.T, newWorld ChangeHoldFactory) {
	t.Helper()

	for _, tc := range []struct {
		name     string
		holder   string
		claimJob string
		want     error
	}{
		{"no lock", "", "", nil},
		{"held job owns both", "lost", lostJob, nil},
		{"other lock", "other", "", changehold.ErrInUse},
		{"other claim", "lost", "job-other", changehold.ErrInUse},
	} {
		t.Run("release preflight/"+tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			ns, ws := holdWorkspace(t, w)
			target := releaseTarget(t, ws.Ref, ws.ID, workspace.InventoryTool)
			if tc.holder != "" {
				lockTestWorkspace(t, w.Workspaces, ns, ws, tc.holder)
			}
			if tc.claimJob != "" {
				insertHoldClaim(t, w, ns, ws.ID, holdClaim("clm-1", tc.claimJob, "null_resource.a"))
			}
			w.Exec(t, OpenHoldStatement(ws.ID.String()))
			w.checkWorkspaceRelease(t, ns.Fence(), ws.ID, target, tc.want)
		})
	}

	t.Run("release preflight/lease and observed jobs", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		ns, ws := holdWorkspace(t, w)
		target := releaseTarget(t, ws.Ref, ws.ID, workspace.InventoryTool)
		w.checkWorkspaceRelease(t, ns.Fence(), ws.ID, target, changehold.ErrNone)
		for _, stmt := range liveHoldStatements(ws.ID.String(), lostJob, w.EmptyBytes, 1) {
			w.Exec(t, stmt)
		}
		w.checkWorkspaceRelease(t, ns.Fence(), ws.ID, target, changehold.ErrJobRuns)
		w.Exec(t, "UPDATE durable_operations SET claim_expires_at_ms = 2 WHERE id = 'op-lost'")
		w.checkWorkspaceRelease(t, ns.Fence(), ws.ID, target, nil)
		w.Exec(t, openHoldOfJob(ws.ID.String(), "job-unseen"))
		w.checkWorkspaceRelease(t, ns.Fence(), ws.ID, target, changehold.ErrChanged)
	})

	t.Run("release preflight/target", func(t *testing.T) {
		t.Parallel()
		testHoldReleaseTarget(t, newWorld(t))
	})
}

func testHoldReleaseTarget(t *testing.T, w ChangeHoldWorld) {
	t.Helper()
	ns, ws := holdWorkspace(t, w)
	w.Exec(t, OpenHoldStatement(ws.ID.String()))
	former, other := ws.Ref, ws.Ref
	former.Name = "former"
	other.Namespace = "other"
	targets := []identity.Object{
		releaseTarget(t, ws.Ref, "ws-other", workspace.InventoryTool),
		releaseTarget(t, former, ws.ID, workspace.InventoryTool),
		releaseTarget(t, other, ws.ID, workspace.InventoryTool),
		releaseTarget(t, ws.Ref, ws.ID, "pulumi"),
	}
	for i := range targets {
		w.checkWorkspaceRelease(t, ns.Fence(), ws.ID, targets[i], workspace.ErrNotFound)
	}
}

func releaseTarget(t *testing.T, ref workspace.Ref, id workspace.ID, tool string) identity.Object {
	t.Helper()
	o, err := identity.UnitObject(tool, ref.Namespace, ref.Name.String())
	if err != nil {
		t.Fatal(err)
	}
	return o.WithUnitID(id.String())
}

func (w ChangeHoldWorld) checkWorkspaceRelease(
	t *testing.T, fence namespace.Fence, id workspace.ID, target identity.Object, want error,
) {
	t.Helper()
	type guard interface {
		CheckHoldRelease(ctx context.Context, target identity.Object, req changehold.ReleaseRequest) error
	}

	req := changehold.ReleaseRequest{Jobs: []string{lostJob}, Reason: "checked"}
	err := w.Claims.WithClaims(t.Context(), id, fence, func(tx workspace.ClaimTx) error {
		g, ok := tx.(guard)
		if !ok {
			return fmt.Errorf("%w: no release preflight on %T", changehold.ErrInvalid, tx)
		}
		return g.CheckHoldRelease(t.Context(), target, req)
	})
	if !errors.Is(err, want) {
		t.Fatalf("release check for %s (%s): got %v, want %v", target, target.UnitID(), err, want)
	}
}
