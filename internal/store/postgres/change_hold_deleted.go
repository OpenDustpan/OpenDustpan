package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// Each locked step resolves the same tombstone under the namespace fence.
// Never keep a transaction open during the blob operations between steps.
func (d *deletedWorkspaceFence) locked(
	ctx context.Context,
	stage string,
	fn func(*workspaceClaimTx, *db.Workspace, *preparedWorkspaceRelease) error,
) error {
	s, in := d.store, d.snapshot.Release
	id, err := in.DeletedWorkspaceTarget(d.snapshot.Owner, d.snapshot.Deleted)
	if err != nil {
		return err
	}

	return s.inFencedUpdateTx(ctx, in.Fence, func(locked auditlock.Tx) error {
		tx := workspaceClaimTx{locked: locked, q: locked.Queries(), ws: id, fence: in.Fence, pending: ""}

		stored, p, err := tx.lockDeletedHolds(ctx, in, d.snapshot.Owner, d.snapshot.Deleted, stage)
		if err != nil {
			return err
		}
		return fn(&tx, stored, p)
	})
}

func (s *Store) releaseDeletedWorkspaceHolds(ctx context.Context, snapshot *changeholdsvc.DeletedSnapshot) error {
	var d deletedWorkspaceFence
	d.store, d.snapshot = s, snapshot
	err := d.locked(ctx, "", func(t *workspaceClaimTx, stored *db.Workspace, p *preparedWorkspaceRelease) error {
		if current := stored.CurrentStateVersionID; current != "" {
			checkErr := t.checkEncryptedParent(ctx, *stored, workspace.StateVersionID(current))
			if errors.Is(checkErr, workspace.ErrUploadDenied) {
				return d.capture(ctx, t, stored)
			}
			if checkErr != nil {
				return checkErr
			}
			if overrideErr := t.appendHoldOverride(ctx, p); overrideErr != nil {
				return overrideErr
			}
		}
		return t.commitPreparedHolds(ctx, p, func() error { return nil })
	})
	if err != nil || d.parent == "" {
		return err
	}
	return snapshot.Fence(ctx, d.before, d.parent, &d)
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
	files, err := recoveryFilesForHolds(ctx, t.q, t.fence.Namespace.String(), rows)
	if err != nil {
		return nil, err
	}
	ends, entry, err := in.PrepareWithRecovery(rows, t.fence, now, files)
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
	deletedAt time.Time, stage string,
) (*db.Workspace, *preparedWorkspaceRelease, error) {
	row, err := t.q.LockDeletedWorkspaceForHoldRelease(ctx, db.LockDeletedWorkspaceForHoldReleaseParams{
		WorkspaceID: t.ws.String(), Namespace: t.fence.Namespace.String(), NamespaceID: owner.String(),
		OriginalName: in.Unit.UnitName(), DeletedAtMs: deletedAt.UnixMilli(), StageID: stage,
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
