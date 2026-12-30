package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// releaseDeletedWorkspaceHolds takes the authorized deleted inventory
// snapshot. Never resolve a missing live workspace through this method.
func (s *Store) releaseDeletedWorkspaceHolds(
	ctx context.Context, in *changehold.Release, owner namespace.ID, deletedAt time.Time,
) error {
	id, err := in.DeletedWorkspaceTarget(owner, deletedAt)
	if err != nil {
		return err
	}

	return s.inFencedUpdateTx(ctx, in.Fence, func(locked auditlock.Tx) error {
		tx := workspaceClaimTx{locked: locked, q: locked.Queries(), ws: id, fence: in.Fence, pending: ""}

		return tx.releaseDeletedHolds(ctx, in, owner, deletedAt)
	})
}

// The namespace fence precedes the deleted workspace lock. A concurrent
// undelete must either encounter the holds or see the committed release.
func (t *workspaceClaimTx) releaseDeletedHolds(
	ctx context.Context, in *changehold.Release, owner namespace.ID, deletedAt time.Time,
) error {
	stored, p, err := t.lockDeletedHolds(ctx, in, owner, deletedAt)
	if err != nil {
		return err
	}
	if current := stored.CurrentStateVersionID; current != "" {
		checkErr := t.checkEncryptedParent(ctx, *stored, workspace.StateVersionID(current))
		if errors.Is(checkErr, workspace.ErrUploadDenied) {
			return workspace.ErrNotFound
		}
		if checkErr != nil {
			return checkErr
		}
		if overrideErr := t.appendHoldOverride(ctx, p); overrideErr != nil {
			return overrideErr
		}
	}
	// No current state or a checked client-encrypted override. Never
	// republish live inventory or release a lock on a deleted workspace.
	return t.commitPreparedHolds(ctx, p, func() error { return nil })
}

func (t *workspaceClaimTx) prepareDeletedHolds(
	ctx context.Context,
	in *changehold.Release,
	visible int64,
) (*preparedWorkspaceRelease, error) {
	now, err := databaseNow(ctx, t.q)
	if err != nil {
		return nil, err
	}
	rows, err := standingHolds(ctx, t.q, t.ws.String(), now)
	if err != nil {
		return nil, err
	}
	ends, entry, err := in.Prepare(rows, t.fence, now)
	if err != nil {
		return nil, err
	}
	if int64(len(ends)) != visible {
		return nil, changehold.ErrChanged
	}
	if claimErr := t.CheckHoldReleaseClaims(ctx); claimErr != nil {
		return nil, claimErr
	}
	for i := range rows {
		if rows[i].HasClaim || rows[i].Lease.Token != 0 || rows[i].Lease.Until.After(now) {
			return nil, changehold.ErrInUse
		}
	}

	var p preparedWorkspaceRelease
	p.ends, p.entry = ends, entry
	return &p, nil
}

func (t *workspaceClaimTx) lockDeletedHolds(
	ctx context.Context,
	in *changehold.Release,
	owner namespace.ID,
	deletedAt time.Time,
) (*db.Workspace, *preparedWorkspaceRelease, error) {
	row, err := t.q.LockDeletedWorkspaceForHoldRelease(ctx, db.LockDeletedWorkspaceForHoldReleaseParams{
		WorkspaceID: t.ws.String(), Namespace: t.fence.Namespace.String(), NamespaceID: owner.String(),
		OriginalName: in.Unit.UnitName(), DeletedAtMs: deletedAt.UnixMilli(),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, workspace.ErrNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("lock deleted workspace for hold release: %w", err)
	}
	stored := row.Workspace
	if stored.LockID != "" || stored.LockHolder != "" || stored.LockReason != "" || stored.LockTokenID != "" ||
		stored.LockJobID != "" || stored.LockedAtMs != 0 {
		return nil, nil, changehold.ErrInUse
	}

	p, err := t.prepareDeletedHolds(ctx, in, row.VisibleHolds)
	return &stored, p, err
}
