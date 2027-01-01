package postgres_test

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestRestoredVersionMarker(t *testing.T) {
	t.Parallel()

	for _, kind := range storetest.RestoreKinds() {
		t.Run(kind.Name+"/workspace", func(t *testing.T) {
			t.Parallel()

			s := openUnitStateStore(t)
			fence, unit := unitStateTofuUnit(t, s)
			id := unit.UnitID()
			version := unitStateTofuRollback(t, s, fence, unit)
			unitStateTofuRelease(t, s, fence, unit)
			s.AssertRestoredVersionForTest(t, id, version, "", version)

			restoreForMarker(t, s, kind)
			s.AssertRestoredVersionForTest(t, id, version, version, "")

			ns, err := s.GetNamespace(t.Context(), fence.Namespace)
			if err != nil {
				t.Fatalf("get restored namespace: %v", err)
			}

			unitStateTofuLock(t, s, ns.Fence(), unit)
			unitStateTofuRelease(t, s, ns.Fence(), unit)
			s.AssertRestoredVersionForTest(t, id, version, version, version)

			w := unitStateTofuLock(t, s, ns.Fence(), unit)
			pending := unitStateTofuPending(t, s, ns.Fence(), w)
			pending.Serial++

			next := unitStateFinalize(t, s, pending, ns.Fence(), "").ID.String()
			if next == version {
				t.Fatal("the later write reused the restored ID")
			}

			s.AssertRestoredVersionForTest(t, id, next, version, version)
			unitStateTofuRelease(t, s, ns.Fence(), unit)
			s.AssertRestoredVersionForTest(t, id, next, version, next)
		})

		for name, suffix := range map[string]string{"stack": "", "invalid stack": ":invalid"} {
			t.Run(kind.Name+"/"+name, func(t *testing.T) {
				t.Parallel()

				checkRestoredStack(t, kind, suffix)
			})
		}
	}
}

// checkRestoredStack restores a stack whose version ID is the digest of its
// checkpoint with suffix, which marks a checkpoint that is not valid.
func checkRestoredStack(t *testing.T, kind storetest.RestoreKind, suffix string) {
	t.Helper()

	s := openUnitStateStore(t)
	fence, unit := unitStatePulumiUnit(t, s)
	u := unitStatePulumiStart(t, s, fence, unit, 0)
	cp := unitStatePulumiCheckpointOf(t, s, u, 0, `{"v":1}`)
	cp.Invalid = suffix != ""

	if _, err := s.PutCheckpoint(t.Context(), cp, fence); err != nil {
		t.Fatalf("put checkpoint: %v", err)
	}

	version := unitStateDigest(cp.Digest) + suffix
	s.AssertRestoredVersionForTest(t, unit.UnitID(), version, "", "")
	unitStatePulumiEnd(t, s, fence, unit)

	restoreForMarker(t, s, kind)
	s.AssertRestoredVersionForTest(t, unit.UnitID(), version, version, "")

	ns, err := s.GetNamespace(t.Context(), fence.Namespace)
	if err != nil {
		t.Fatalf("get restored namespace: %v", err)
	}

	next := unitStatePulumiCheckpoint(t, s, ns.Fence(), unit)
	s.AssertRestoredVersionForTest(t, unit.UnitID(), next, version, "")
	unitStatePulumiEnd(t, s, ns.Fence(), unit)
	s.AssertRestoredVersionForTest(t, unit.UnitID(), next, version, next)
}

func restoreForMarker(t *testing.T, s storetest.PortableRestoreStore, kind storetest.RestoreKind) {
	t.Helper()

	ctx := t.Context()
	files, sum, descs := storetest.PortableFiles(t, s)

	_, err := s.StagePortable(
		ctx,
		storetest.PortableOpener(files),
		backup.WantOf(sum),
		descs,
		storetest.StageAs(t, s),
	)
	if err != nil {
		t.Fatalf("stage portable backup: %v", err)
	}

	t.Cleanup(func() {
		if err := s.DiscardStaging(context.WithoutCancel(ctx)); err != nil {
			t.Errorf("discard staging: %v", err)
		}
	})

	storetest.ApplyStagedAs(t, s, kind)
}
