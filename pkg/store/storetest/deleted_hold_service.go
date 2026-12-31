package storetest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type deletedServiceStore interface {
	changeholdsvc.DeletedCommitStore
	audit.Store
}

func testAuthorizedDeleted(t *testing.T, newWorld ChangeHoldFactory) {
	t.Helper()
	testDeletedPreviews(t, newWorld)
	t.Run("authorized deleted/plaintext", func(t *testing.T) {
		t.Parallel()
		testDeletedFenceRelease(t, newWorld(t))
	})
	t.Run("authorized deleted/races", func(t *testing.T) {
		t.Parallel()
		testDeletedFenceRaces(t, newWorld(t))
	})
	t.Run("authorized deleted/rollback", func(t *testing.T) {
		t.Parallel()
		testDeletedFenceRollback(t, newWorld(t))
	})
	t.Run("authorized deleted/stack", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		c := newDeletedStackRelease(t, w)
		checkAuthorizedDeleted(t, w, &c.request)
		_, err := w.Updates.RestoreStack(
			t.Context(),
			c.gone.ID,
			"",
			c.request.Fence,
			lifecycleEntry(c.gone.Ref.Namespace, "unit:restore"),
		)
		if err != nil {
			t.Fatal(err)
		}
	})
	t.Run("authorized deleted/workspace", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		ns := newWorkspaceNamespace(t, w.Workspaces, "acme")
		gone := deleteTestWorkspace(t, w.Workspaces, ns)
		w.Exec(t, openHoldOfJob(gone.ID.String(), "job-1"))
		w.Exec(t, "UPDATE change_holds SET namespace_id=(SELECT id FROM namespaces WHERE name='acme'), tool='opentofu'")
		var in changehold.Release
		in.Unit = releaseTarget(t, gone.Ref, gone.ID, workspace.InventoryTool)
		in.Fence = ns.Fence()
		in.Principal.Kind, in.Principal.Subject = identity.KindPerson, "admin"
		in.By.Channel = audit.ChannelAPI
		in.Request = changehold.ReleaseRequest{Jobs: []string{"job-1"}, Reason: releaseReason}
		checkAuthorizedDeleted(t, w, &in)
		_, err := w.Workspaces.RestoreWorkspace(
			t.Context(),
			gone.ID,
			"",
			ns.Fence(),
			lifecycleEntry(ns.Name, "unit:restore"),
		)
		if err != nil {
			t.Fatal(err)
		}
		checkLiveMiss(t, w, &in)
	})
}

func checkAuthorizedDeleted(t *testing.T, w ChangeHoldWorld, in *changehold.Release) {
	t.Helper()
	s, ok := w.Workspaces.(deletedServiceStore)
	if !ok {
		t.Fatal("missing deleted service store")
	}
	svc := changeholdsvc.NewDeletedReleaseService(
		changeholdsvc.ReleaseGuard{Authorizer: identity.AdminOnly{}, Audit: s},
		s,
	)
	ctx := t.Context()
	if err := s.CommitDeletedHolds(ctx, nil); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("nil grant: %v", err)
	}
	if err := svc.Release(ctx, in); !errors.Is(err, inventory.ErrUnitNotFound) {
		t.Fatalf("hidden target: %v", err)
	}
	in.Principal.Admin = true
	if err := svc.Release(ctx, in); err != nil {
		t.Fatalf("authorized: %v", err)
	}
	if err := svc.Release(ctx, in); !errors.Is(err, changehold.ErrNone) {
		t.Fatalf("duplicate: %v", err)
	}
	entries := listReleaseEntries(t, w.Workspaces, in.Fence.Namespace)
	if len(entries) < 3 || entries[0].Outcome != audit.OutcomeDenied || entries[1].Outcome != audit.OutcomeSuccess ||
		entries[2].Outcome != audit.OutcomeDenied ||
		entries[1].ObjectID != in.Unit.UnitID() {
		t.Fatalf("audit: %+v", entries)
	}
}

func checkLiveMiss(t *testing.T, w ChangeHoldWorld, in *changehold.Release) {
	t.Helper()
	s, ok := w.Workspaces.(deletedServiceStore)
	if !ok {
		t.Fatal("no deleted service")
	}
	svc := changeholdsvc.NewDeletedReleaseService(
		changeholdsvc.ReleaseGuard{Authorizer: identity.AdminOnly{}, Audit: s},
		s,
	)
	if err := svc.Release(t.Context(), in); !errors.Is(err, inventory.ErrUnitNotFound) {
		t.Fatalf("accepted live unit: %v", err)
	}
}
