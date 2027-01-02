package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/claimplan/claimplantest"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// ClaimTouchStore is an optional RestoreStore capability for the claim touch
// case of the restore suite: the claim port and the read ports of the claim
// registry.
type ClaimTouchStore interface {
	workspace.ClaimStore
	workspace.ClaimWorkspaces
	workspace.ClaimVersions
}

// testRestoreKeepsTheTouchedBaseCheck proves that a restore keeps the
// touched-base check of the apply claims. A backup holds no claim touch, and a
// restore leaves the touches empty, so the restore records a touch of every
// address for each workspace, at the latest finalize time of the workspace.
// After the restore, a claim on a base before the current version is refused
// as stale, and claims on the current version and on a version that commits
// after the restore are accepted.
func testRestoreKeepsTheTouchedBaseCheck(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()
		restoreKeepsTheTouchedBaseCheck(t, newStore, kind)
	})
}

// restoreKeepsTheTouchedBaseCheck is testRestoreKeepsTheTouchedBaseCheck for
// one kind of restore.
func restoreKeepsTheTouchedBaseCheck(t *testing.T, newStore RestoreFactory, kind RestoreKind) {
	t.Helper()

	src := newStore(t)
	dst := newStore(t)

	if _, ok := dst.(ClaimTouchStore); !ok {
		t.Skip("the store keeps no apply claims")
	}

	ps := portableRestoreStores(t, src, dst)
	seeded := seedTwoStateVersions(t, ps.src)
	acme, ws, older, current := seeded.ns, seeded.ws, seeded.older, seeded.current

	sink, sum, files := exportPortable(t, ps.src)

	_, stageErr := ps.dst.StagePortable(t.Context(), sink.read, backup.WantOf(sum), files, StageAs(t, ps.dst))
	if stageErr != nil {
		t.Fatalf("stage portable backup: %v", stageErr)
	}

	ApplyStagedAs(t, ps.dst, kind)

	claims, ok := ps.dst.(ClaimTouchStore)
	if !ok {
		t.Fatal("the restored store keeps no apply claims")
	}

	registry, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces:    claims,
		Versions:      claims,
		Deleted:       nil,
		Manual:        nil,
		Plans:         claimplantest.Managed,
		CheckApplyJob: func(context.Context, string, workspace.ID) error { return nil },
		Store:         claims,
		Clock:         nil,
		Now:           time.Now,
		Lease:         0,
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	// The restore raised the failover version of the namespace.
	fence := mustGetNamespace(t, ps.dst, acme.Name).Fence()

	request := func(base workspace.StateVersionID, address string) *workspace.RegisterClaimRequest {
		return &workspace.RegisterClaimRequest{
			ViaJobToken: false, WorkspaceID: ws, Base: base, Addresses: []string{address}, Replace: false,
			Principal: "ada", JobID: "", Trigger: "", Audit: workspacetest.AcceptEntry(fence),
		}
	}

	_, err = registry.Register(t.Context(), request(older, "aws_instance.a"), fence)
	if touched, _ := errors.AsType[*workspace.TouchedBaseError](err); touched == nil || touched.Version != current {
		t.Fatalf("claim on a base before the restore = %v, want a TouchedBaseError of %s", err, current)
	}

	if _, err = registry.Register(t.Context(), request(current, "aws_instance.a"), fence); err != nil {
		t.Fatalf("claim on the current version after the restore = %v", err)
	}

	later := finalizeAfterRestore(t, ps.dst, claims, mustGetNamespace(t, ps.dst, acme.Name), ws)

	if _, err = registry.Register(t.Context(), request(later, "aws_instance.b"), fence); err != nil {
		t.Fatalf("claim on a version that committed after the restore = %v", err)
	}
}

// finalizeAfterRestore commits a third version on the restored workspace ws,
// with a finalize time before the times of the restored versions, as a clock
// that is behind gives. The store stamps the finalize after the latest one of
// the workspace, so the version comes after the touch of the restore.
func finalizeAfterRestore(
	t *testing.T, s BackupStore, claims ClaimTouchStore, ns namespace.Namespace, ws workspace.ID,
) workspace.StateVersionID {
	t.Helper()

	w, err := claims.GetWorkspaceByID(t.Context(), ws)
	if err != nil {
		t.Fatalf("read the restored workspace: %v", err)
	}

	locked := lockTestWorkspace(t, s, ns, w, "alice")
	declared := createPendingVersion(t, s, ns,
		newPendingVersion(t, locked, locked.Lock.ID, stateInput("l1", "v3", 3)))
	if err := finalizeRecorded(t, s, ns.Fence(), finalizedVersion(declared, now(), "v3")); err != nil {
		t.Fatalf("finalize the version after the restore: %v", err)
	}

	unlockTestWorkspace(t, s, ns, w.Ref)

	return declared.ID
}

// twoStateVersions is what seedTwoStateVersions made: the namespace, the
// workspace, and its versions of serials 1 (older) and 2 (current).
type twoStateVersions struct {
	ns             namespace.Namespace
	ws             workspace.ID
	older, current workspace.StateVersionID
}

// seedTwoStateVersions makes the namespace acme with the workspace network and
// two finalized state versions on it, of serials 1 and 2. The second is
// current.
func seedTwoStateVersions(t *testing.T, s BackupStore) twoStateVersions {
	t.Helper()

	acme := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: now(), Name: "acme", PrimaryInstallation: "us-east", FailoverVersion: 1,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}

	if err := s.CreateNamespace(t.Context(), acme); err != nil {
		t.Fatalf("create namespace %q: %v", acme.Name, err)
	}

	locked := lockTestWorkspace(t, s, acme, createTestWorkspace(t, s, acme, "network"), "alice")

	var ids [2]workspace.StateVersionID

	for i := range ids {
		serial := int64(i + 1)
		content := "v" + string(rune('1'+i))
		declared := createPendingVersion(t, s, acme,
			newPendingVersion(t, locked, locked.Lock.ID, stateInput("l1", content, serial)))

		done := finalizedVersion(declared, now().Add(time.Duration(serial)*time.Hour), content)
		if err := finalizeRecorded(t, s, acme.Fence(), done); err != nil {
			t.Fatalf("finalize state version %d: %v", serial, err)
		}

		ids[i] = declared.ID
	}

	return twoStateVersions{ns: acme, ws: locked.ID, older: ids[0], current: ids[1]}
}
