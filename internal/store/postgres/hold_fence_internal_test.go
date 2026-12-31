package postgres

import (
	"context"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// PublishHoldFenceForTest exposes only the state part of the transaction to
// the common SQL suite. No release entry point exists on the store.
func (s *Store) PublishHoldFenceForTest(
	ctx context.Context,
	fence namespace.Fence,
	w workspace.Workspace,
	sv workspace.StateVersion,
	expect workspace.StateVersionID,
) error {
	return s.WithClaims(ctx, w.ID, fence, func(tx workspace.ClaimTx) error {
		t, ok := tx.(*workspaceClaimTx)
		if !ok {
			return workspace.ErrUploadDenied
		}
		return s.publication(t.locked, t.fence).fenceUnlockedInTx(ctx, w, sv, expect)
	})
}
