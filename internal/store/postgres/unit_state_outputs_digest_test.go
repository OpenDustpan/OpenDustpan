package postgres_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// An update can end with the previous version still current. Its final
// pointer alone cannot identify a new set of root outputs.
func TestOutputVersionWithoutCheckpoint(t *testing.T) {
	t.Parallel()

	s := openUnitStateStore(t)
	fence, unit := unitStatePulumiUnit(t, s)
	prior := unitStatePulumiCheckpoint(t, s, fence, unit)
	unitStatePulumiEnd(t, s, fence, unit)
	before, ok, err := s.Jobs().FinalVersion(t.Context(), fence.Namespace, unit.UnitID())
	if err != nil || !ok || before.VersionID != prior {
		t.Fatal("the first checkpoint must be final")
	}

	u := unitStatePulumiStart(t, s, fence, unit, 0)
	checkWrongLeaseCheckpoint(t, s, fence, u)
	if unitStateVersion(t, s, fence.Namespace, unit.UnitID()) != prior {
		t.Fatal("the refused checkpoint changed the current version")
	}
	after, ok, err := s.Jobs().FinalVersion(t.Context(), fence.Namespace, unit.UnitID())
	if err != nil || !ok || after != before {
		t.Fatal("the refused checkpoint changed the final version")
	}

	unitStatePulumiEnd(t, s, fence, unit)
	final, ok, err := s.Jobs().FinalVersion(t.Context(), fence.Namespace, unit.UnitID())
	if err != nil || !ok || final.VersionID != prior {
		t.Fatal("an update without a checkpoint must keep the previous version ID")
	}
}

func checkWrongLeaseCheckpoint(t *testing.T, s *postgres.Store, fence namespace.Fence, u stack.Update) {
	t.Helper()

	const deployment = `{"resources":[{"type":"pulumi:pulumi:Stack","outputs":{"region":"west"}}]}`
	cp := unitStatePulumiCheckpointOf(t, s, u, 1, deployment)
	cp.Lease[0] ^= 1

	known, err := s.PutCheckpoint(t.Context(), cp, fence)
	if known || !errors.Is(err, stack.ErrWrongUpdateState) {
		t.Fatal("a checkpoint with the wrong lease must return false and ErrWrongUpdateState")
	}
	if _, err = s.CheckpointByUpdate(t.Context(), u.Ref, u.ID); !errors.Is(err, stack.ErrNoState) {
		t.Fatal("the refused write must leave no checkpoint for this update")
	}
}

// Only the last write under the lock becomes final. The earlier outputs
// cannot supply missing outputs on that version.
func TestOutputVersionAtRelease(t *testing.T) {
	t.Parallel()

	s := openUnitStateStore(t)
	fence, unit := unitStateTofuUnit(t, s)
	w := unitStateTofuLock(t, s, fence, unit)
	next := writeOutputVersions(t, s, fence, w)
	assertNoFinalVersion(t, s, fence.Namespace, unit.UnitID())

	release, err := s.GetWorkspaceByID(t.Context(), w.ID)
	if err != nil {
		t.Fatal("read locked workspace")
	}
	at := time.UnixMilli(unitStateWriteAtMs + 2000).UTC()
	release.LastRelease = workspace.Release{
		At: at, LockID: w.Lock.ID, Holder: w.Lock.Holder, By: writeStateHolder, Kind: workspace.ReleaseNormal,
	}
	release.Lock = workspace.Lock{LockedAt: time.Time{}, ID: "", Holder: "", Reason: "", TokenID: "", JobID: ""}
	release.UpdatedAt = at
	release.Revision++
	stale := fence
	stale.FailoverVersion++
	if err = s.SaveWorkspace(t.Context(), release, stale); !errors.Is(err, namespace.ErrFenced) {
		t.Fatal("a release with a stale fence must return ErrFenced")
	}
	assertNoFinalVersion(t, s, fence.Namespace, unit.UnitID())
	locked, err := s.GetWorkspaceByID(t.Context(), w.ID)
	if err != nil || locked.Lock != w.Lock || locked.Revision != release.Revision-1 {
		t.Fatal("the refused release changed the workspace")
	}

	if err = s.SaveWorkspace(t.Context(), release, fence); err != nil {
		t.Fatal("release with the current fence")
	}
	final, ok, err := s.Jobs().FinalVersion(t.Context(), fence.Namespace, unit.UnitID())
	if err != nil || !ok || final.VersionID != next.String() {
		t.Fatal("the release must finalize the second version")
	}
}

func writeOutputVersions(
	t *testing.T, s *postgres.Store, fence namespace.Fence, w workspace.Workspace,
) workspace.StateVersionID {
	t.Helper()

	first := unitStateTofuPending(t, s, fence, w)
	first.Outputs = []byte("opaque")
	unitStateFinalize(t, s, first, fence, "")
	stored, err := s.CurrentStateVersion(t.Context(), w.ID)
	if err != nil || stored.ID != first.ID || len(stored.Outputs) == 0 {
		t.Fatal("the first version must have an outputs document")
	}

	next := unitStatePending(t, w)
	next.Holder = w.Lock.Holder
	next.LockID = w.Lock.ID
	next.UnlockedWrite = false
	next.Serial = first.Serial + 1
	if err = s.CreateStateVersion(t.Context(), next, fence, unitStatePendingCap); err != nil {
		t.Fatal("create second state version")
	}
	unitStateFinalize(t, s, next, fence, "")
	current, err := s.CurrentStateVersion(t.Context(), w.ID)
	if err != nil || current.ID != next.ID || len(current.Outputs) != 0 {
		t.Fatal("the second version must be current with no outputs document")
	}

	return next.ID
}
