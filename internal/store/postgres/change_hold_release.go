package postgres

import (
	"context"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// CheckHoldRelease checks the authorized target against the live workspace
// locked by WithClaims. A release must publish in this same transaction.
func (t *workspaceClaimTx) CheckHoldRelease(
	ctx context.Context, target identity.Object, req changehold.ReleaseRequest,
) error {
	_, err := t.readForHoldRelease(ctx, target, req)

	return err
}

type preparedWorkspaceRelease struct {
	workspace workspace.Workspace
	ends      []changehold.Hold
	entry     audit.Entry
}

// prepareHoldRelease prepares the entire batch under the namespace and
// workspace locks of WithClaims. Only that transaction can use the result.
func (t *workspaceClaimTx) prepareHoldRelease(
	ctx context.Context, in *changehold.Release,
) (*preparedWorkspaceRelease, error) {
	if in == nil {
		return nil, identity.ErrUnauthenticated
	}

	checked, err := t.readForHoldRelease(ctx, in.Unit, in.Request)
	if err != nil {
		return nil, err
	}

	// WithClaims verified t.fence against the database before locking the
	// workspace. Compare the authorization to that fence, not to itself.
	files, err := recoveryFilesForHolds(ctx, t.q, t.fence.Namespace.String(), checked.rows)
	if err != nil {
		return nil, err
	}
	ends, entry, err := in.PrepareWithRecovery(checked.rows, t.fence, checked.now, files)
	if err != nil {
		return nil, err
	}

	return &preparedWorkspaceRelease{workspace: checked.workspace, ends: ends, entry: entry}, nil
}

type workspaceHoldRead struct {
	workspace workspace.Workspace
	rows      []changehold.Row
	now       time.Time
}

func (t *workspaceClaimTx) readForHoldRelease(
	ctx context.Context, target identity.Object, req changehold.ReleaseRequest,
) (*workspaceHoldRead, error) {
	w, err := t.Workspace(ctx)
	if err != nil {
		return nil, err
	}

	// A rename can change which policy applies even when the ID still matches.
	if !target.IsUnit() || target.Tool() != workspace.InventoryTool || target.UnitID() != w.ID.String() ||
		target.Namespace() != w.Ref.Namespace || target.UnitName() != w.Ref.Name.String() {
		return nil, workspace.ErrNotFound
	}

	now, err := databaseNow(ctx, t.q)
	if err != nil {
		return nil, err
	}

	rows, err := standingHolds(ctx, t.q, w.ID.String(), now)
	if err != nil {
		return nil, err
	}
	if err := req.CheckWorkspaceLock(&w, rows, now); err != nil {
		return nil, err
	}

	if err := t.CheckHoldReleaseClaims(ctx); err != nil {
		return nil, err
	}

	return &workspaceHoldRead{workspace: w, rows: rows, now: now}, nil
}
