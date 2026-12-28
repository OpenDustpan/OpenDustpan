package workspace_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// TestMemoryClaimStoreConformance runs the claim conformance suite against
// the in-memory claim store.
func TestMemoryClaimStoreConformance(t *testing.T) {
	t.Parallel()

	workspacetest.RunClaimStore(t, func(t *testing.T) workspacetest.ClaimBackend {
		t.Helper()

		return workspacetest.NewMemoryClaimBackend()
	})
}

// TestStrictWaitAfterUpload checks that the holder can publish state while
// jobs wait. The upload changes its client serial but not the order of the jobs.
func TestStrictWaitAfterUpload(t *testing.T) {
	t.Parallel()
	store := workspacetest.NewMemoryClaimBackend()
	ws, fence, head := workspacetest.SeedClaimWait(t, store)
	ctx := t.Context()
	read := func(serial int64) ([]workspace.ClaimWait, error) {
		if err := store.RecordClientSerial(ws, head.HolderID, serial); err != nil {
			t.Fatal(err)
		}
		var rows []workspace.ClaimWait
		err := store.WithClaims(ctx, ws, fence, func(tx workspace.ClaimTx) error {
			var err error
			rows, err = tx.Waits(ctx)
			return err
		})
		return rows, err
	}
	rows, err := read(7)
	if err != nil || len(rows) != 2 || rows[0] != head {
		t.Fatalf("queue changed after upload: %v", err)
	}
	rows, err = read(-1)
	if !errors.Is(err, workspace.ErrInvalidWait) || len(rows) != 0 {
		t.Fatalf("invalid client serial exposed %d waits: %v", len(rows), err)
	}
}
