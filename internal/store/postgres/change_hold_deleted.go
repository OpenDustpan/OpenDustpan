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
	row, err := t.q.LockDeletedWorkspaceForHoldRelease(ctx, db.LockDeletedWorkspaceForHoldReleaseParams{
		WorkspaceID: t.ws.String(), Namespace: t.fence.Namespace.String(), NamespaceID: owner.String(),
		OriginalName: in.Unit.UnitName(), DeletedAtMs: deletedAt.UnixMilli(),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return workspace.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("lock deleted workspace for hold release: %w", err)
	}
	if row.LockID != "" || row.LockHolder != "" || row.LockReason != "" || row.LockTokenID != "" ||
		row.LockJobID != "" || row.LockedAtMs != 0 {
		return changehold.ErrInUse
	}

	return t.commitDeletedHolds(ctx, in, row.VisibleHolds)
}

func (t *workspaceClaimTx) commitDeletedHolds(ctx context.Context, in *changehold.Release, visible int64) error {
	now, err := databaseNow(ctx, t.q)
	if err != nil {
		return err
	}
	rows, err := standingHolds(ctx, t.q, t.ws.String(), now)
	if err != nil {
		return err
	}
	ends, entry, err := in.Prepare(rows, t.fence, now)
	if err != nil {
		return err
	}
	if int64(len(ends)) != visible {
		return changehold.ErrChanged
	}
	if claimErr := t.CheckHoldReleaseClaims(ctx); claimErr != nil {
		return claimErr
	}
	for i := range rows {
		if rows[i].HasClaim || rows[i].Lease.Token != 0 || rows[i].Lease.Until.After(now) {
			return changehold.ErrInUse
		}
	}

	// The locked lookup excluded all state. Keep the tombstone intact.
	var p preparedWorkspaceRelease
	p.ends, p.entry = ends, entry
	return t.commitPreparedHolds(ctx, &p, func() error { return nil })
}
