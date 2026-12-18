package storetest

import (
	"errors"
	"testing"
	"time"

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
// address for the current version of each workspace. After the restore, a
// claim on a base before the current version is refused as stale, and a claim
// on the current version is accepted.
func testRestoreKeepsTheTouchedBaseCheck(t *testing.T, newStore RestoreFactory) {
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

	if _, err := ps.dst.StagePortable(t.Context(), sink.read, sum, files, StageAs(t, ps.dst)); err != nil {
		t.Fatalf("stage portable backup: %v", err)
	}

	if err := ps.dst.ApplyStaging(t.Context()); err != nil {
		t.Fatalf("apply staged backup: %v", err)
	}

	claims, ok := ps.dst.(ClaimTouchStore)
	if !ok {
		t.Fatal("the restored store keeps no apply claims")
	}

	registry, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces: claims, Versions: claims, Deleted: nil, Manual: nil, Store: claims, Now: nil, Lease: 0,
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	// The restore raised the failover version of the namespace.
	fence := mustGetNamespace(t, ps.dst, acme.Name).Fence()

	request := func(base workspace.StateVersionID) *workspace.RegisterClaimRequest {
		return &workspace.RegisterClaimRequest{
			ViaJobToken: false, WorkspaceID: ws, Base: base, Addresses: []string{"aws_instance.a"}, Replace: false,
			Principal: "ada", JobID: "", Trigger: "", Audit: workspacetest.AcceptEntry(fence),
		}
	}

	_, err = registry.Register(t.Context(), request(older), fence)
	if touched, _ := errors.AsType[*workspace.TouchedBaseError](err); touched == nil || touched.Version != current {
		t.Fatalf("claim on a base before the restore = %v, want a TouchedBaseError of %s", err, current)
	}

	if _, err = registry.Register(t.Context(), request(current), fence); err != nil {
		t.Fatalf("claim on the current version after the restore = %v", err)
	}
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
