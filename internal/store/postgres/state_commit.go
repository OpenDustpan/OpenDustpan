package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// stateCommit wraps a fenced state version commit in one transaction.
type stateCommit struct {
	store *Store
	fence namespace.Fence
}

// newStateCommit builds the unexported transaction guard for state version
// commits only. It marks a state version current only inside one fenced
// transaction. Lock writes do not use it: they go through SaveWorkspace in
// one fenced transaction.
func newStateCommit(store *Store, fence namespace.Fence) stateCommit {
	return stateCommit{store: store, fence: fence}
}

func (c stateCommit) FinalizeStateVersion(ctx context.Context, sv workspace.StateVersion) error {
	return c.commitFinalize(ctx, sv, nil)
}

func (c stateCommit) FinalizeStateVersionExpecting(
	ctx context.Context, sv workspace.StateVersion, expect workspace.StateVersionID,
) error {
	return c.commitFinalize(ctx, sv, &expect)
}

// FinalizeStateVersionForClaim finalizes sv as FinalizeStateVersionExpecting
// does with c.Expect, and checks in the same transaction, under the workspace
// row lock, that the claim of c is live for the stored version.
func (c stateCommit) FinalizeStateVersionForClaim(
	ctx context.Context, sv workspace.StateVersion, claim workspace.ClaimFinalize,
) error {
	row, err := codec.FinalizeStateVersionRow(sv)
	if err != nil {
		return err
	}

	return c.store.inFencedTx(ctx, c.fence, func(q *db.Queries) error {
		tx := unitStateTx{q: q, logger: c.store.logger}

		wrow, guardErr := checkFinalizeGuards(ctx, q, sv, row, &claim.Expect)
		if guardErr != nil {
			return guardErr
		}

		if liveErr := checkClaimLive(ctx, q, row.ID, claim); liveErr != nil {
			return liveErr
		}

		return writeFinalize(ctx, tx, wrow, row)
	})
}

// checkClaimLive returns ErrClaimEnded unless the claim of c is live for the
// stored version versionID. The query locks the claim row FOR SHARE, so an end
// of the claim waits for this transaction.
func checkClaimLive(ctx context.Context, q *db.Queries, versionID string, c workspace.ClaimFinalize) error {
	_, err := q.GetLiveClaimOfStateVersion(ctx, db.GetLiveClaimOfStateVersionParams{
		ClaimID: c.ClaimID, VersionID: versionID, NowMs: codec.Millis(c.Now),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: claim %s", workspace.ErrClaimEnded, c.ClaimID)
	}

	if err != nil {
		return fmt.Errorf("read claim of the finalize: %w", err)
	}

	return nil
}

// commitFinalize finalizes sv in one fenced transaction, with the expected
// current version when expect is set.
func (c stateCommit) commitFinalize(
	ctx context.Context, sv workspace.StateVersion, expect *workspace.StateVersionID,
) error {
	row, err := codec.FinalizeStateVersionRow(sv)
	if err != nil {
		return err
	}

	return c.store.inFencedTx(ctx, c.fence, func(q *db.Queries) error {
		return finalizeInTx(ctx, unitStateTx{q: q, logger: c.store.logger}, sv, row, expect)
	})
}
