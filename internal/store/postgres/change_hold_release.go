package postgres

import (
	"context"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// CheckHoldRelease checks the authorized target against the live workspace
// locked by WithClaims. A release must publish in this same transaction.
func (t *workspaceClaimTx) CheckHoldRelease(
	ctx context.Context, target identity.Object, req changehold.ReleaseRequest,
) error {
	w, err := t.Workspace(ctx)
	if err != nil {
		return err
	}

	// A rename can change which policy applies even when the ID still matches.
	if !target.IsUnit() || target.Tool() != workspace.InventoryTool || target.UnitID() != w.ID.String() ||
		target.Namespace() != w.Ref.Namespace || target.UnitName() != w.Ref.Name.String() {
		return workspace.ErrNotFound
	}

	now, err := databaseNow(ctx, t.q)
	if err != nil {
		return err
	}

	rows, err := standingHolds(ctx, t.q, w.ID.String(), now)
	if err != nil {
		return err
	}
	if err := req.CheckWorkspaceLock(&w, rows, now); err != nil {
		return err
	}

	return t.CheckHoldReleaseClaims(ctx)
}
