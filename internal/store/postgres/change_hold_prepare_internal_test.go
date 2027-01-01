package postgres

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/storetest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func TestPrepareWorkspaceRelease(t *testing.T) {
	t.Parallel()
	s := openChangeOrderStore(t)
	gateUnitFixture(t, s)
	exec := func(stmt string) { coExec(t, s, stmt) }
	storetest.CheckWorkspaceRelease(t, s, exec, func(
		ctx context.Context, tx workspace.ClaimTx, in *changehold.Release,
	) ([]changehold.Hold, audit.Entry, error) {
		locked, ok := tx.(*workspaceClaimTx)
		if !ok {
			t.Fatalf("claim transaction is %T", tx)
		}
		result, err := locked.prepareHoldRelease(ctx, in)
		if err != nil {
			if result != nil {
				t.Fatal("refusal returned a prepared release")
			}
			return nil, audit.Entry{}, err
		}
		if result.workspace.ID != locked.ws {
			t.Fatal("release prepared for another workspace")
		}
		return result.ends, result.entry, nil
	})
}
