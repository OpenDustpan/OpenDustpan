package postgres

import (
	"context"
	"fmt"
	"strconv"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type deletedWorkspaceFence struct {
	store      *Store
	snapshot   *changeholdsvc.DeletedSnapshot
	before     workspace.Workspace
	parent     workspace.StateVersionID
	generation int64
	staged     workspace.StateVersionID
}

// Stage reserves the sealed blob key with no upload capability.
func (d *deletedWorkspaceFence) Stage(ctx context.Context, sv workspace.StateVersion) error {
	if d.staged != "" || sv.ID == "" || sv.Workspace != d.before.ID {
		return workspace.ErrUploadDenied
	}
	if sv.FenceBy != d.snapshot.Release.Principal.Subject || !sv.Sealed || !sv.Upload.IsZero() || sv.Origin.Job != "" {
		return workspace.ErrUploadDenied
	}
	pending, err := codec.PendingStateVersionRow(sv)
	if err != nil {
		return err
	}
	d.staged = sv.ID
	return d.locked(ctx, "", func(t *workspaceClaimTx, row *db.Workspace, _ *preparedWorkspaceRelease) error {
		if err := d.recheck(ctx, t, row); err != nil {
			return err
		}
		if err := checkFenceCurrent(ctx, t.q, row.ID, d.parent, sv.Serial); err != nil {
			return err
		}
		return insertStateVersion(ctx, t.q, pending, "")
	})
}

// Publish rechecks the entire release after staging, before ending any hold.
func (d *deletedWorkspaceFence) Publish(ctx context.Context, f *changeholdsvc.WorkspaceFence) (bool, error) {
	if !d.matchesStage(f) {
		return true, workspace.ErrUploadDenied
	}
	// Only a successful callback lets the transaction attempt COMMIT.
	// An error after that point can mean the candidate is already current.
	ready := false
	err := d.locked(
		ctx,
		d.staged.String(),
		func(t *workspaceClaimTx, row *db.Workspace, p *preparedWorkspaceRelease) error {
			if err := d.recheck(ctx, t, row); err != nil {
				return err
			}
			pub := d.store.publication(t.locked, t.fence)
			if err := pub.checkUnlockedFence(&d.before, &f.Candidate, d.parent); err != nil {
				return err
			}
			if err := checkFenceCurrent(ctx, t.q, row.ID, d.parent, f.Candidate.Serial); err != nil {
				return err
			}
			candidate := workspaceHoldFence{before: d.before, after: d.before, current: d.parent, version: f.Candidate}
			if err := t.checkHoldFence(ctx, p, &candidate); err != nil {
				return err
			}
			p.entry.Version = strconv.FormatInt(f.Candidate.Serial, 10)
			publishErr := t.commitPreparedHolds(ctx, p, func() error {
				return d.publishDeleted(ctx, pub, f.Candidate)
			})
			if publishErr == nil {
				ready = true
			}
			return publishErr
		},
	)
	return !ready && err != nil, err
}

func (d *deletedWorkspaceFence) matchesStage(f *changeholdsvc.WorkspaceFence) bool {
	return f != nil && d.staged != "" && f.Candidate.ID == d.staged && f.Expect == d.parent &&
		f.Before == d.before && f.After == d.before
}

func (d *deletedWorkspaceFence) capture(ctx context.Context, t *workspaceClaimTx, row *db.Workspace) error {
	row.Name = d.snapshot.Release.Unit.UnitName()
	d.before = workspaceFromRow(*row, d.snapshot.Owner.String())
	d.parent = workspace.StateVersionID(row.CurrentStateVersionID)
	d.generation = row.StateGeneration
	return d.recheck(ctx, t, row)
}

// A final state could close jobs or trigger followers. Never release a
// deleted source through the publishing path while such consumers exist.
func (d *deletedWorkspaceFence) recheck(ctx context.Context, t *workspaceClaimTx, row *db.Workspace) error {
	row.Name = d.snapshot.Release.Unit.UnitName()
	if row.CurrentStateVersionID != d.parent.String() || row.StateGeneration != d.generation ||
		workspaceFromRow(*row, d.snapshot.Owner.String()) != d.before {
		return workspace.ErrConcurrentModification
	}
	busy, err := t.q.DeletedFenceHasConsumers(ctx, row.ID)
	if err != nil {
		return fmt.Errorf("check deleted state consumers: %w", err)
	}
	if busy {
		return changehold.ErrInUse
	}
	return nil
}

// A deleted unit keeps its version history. Publish the new lineage and
// version pointer without creating a live inventory row or a live change.
func (d *deletedWorkspaceFence) publishDeleted(
	ctx context.Context,
	pub publicationTx,
	sv workspace.StateVersion,
) error {
	row, err := codec.FinalizeStateVersionRow(sv)
	if err != nil {
		return err
	}
	row, err = stampAfterLatest(ctx, pub.q, row)
	if err != nil {
		return err
	}
	if err := finalizeVersionRow(ctx, pub.q, row, d.parent.String()); err != nil {
		return err
	}
	if err := pub.publishWorkspaceVersion(ctx, row); err != nil {
		return err
	}
	return publishFinalFence(ctx, pub.unitStateTx, d.before, d.before.ID.String(), row)
}
