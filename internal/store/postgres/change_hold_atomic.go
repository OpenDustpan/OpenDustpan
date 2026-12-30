package postgres

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type unlockedHoldFence struct {
	revision int64
	current  workspace.StateVersionID
	version  workspace.StateVersion
}

// releaseUnlockedHolds is the commit step for an authorized release with a
// staged plaintext fence. No blob operation can run under these locks.
func (s *Store) releaseUnlockedHolds(ctx context.Context, in *changehold.Release, f *unlockedHoldFence) error {
	if in == nil || f == nil || f.current == "" || in.Unit.UnitID() != f.version.Workspace.String() {
		return workspace.ErrUploadDenied
	}

	return s.WithClaims(ctx, f.version.Workspace, in.Fence, func(tx workspace.ClaimTx) error {
		t, ok := tx.(*workspaceClaimTx)
		if !ok {
			return workspace.ErrUploadDenied
		}
		p, err := t.prepareHoldRelease(ctx, in)
		if err != nil {
			return err
		}
		if err := t.checkVisibleOpenings(ctx, p); err != nil {
			return err
		}
		if err := t.checkHoldFence(ctx, p, f); err != nil {
			return err
		}

		return t.commitHoldFence(ctx, s.publication(t.locked, t.fence), p, f)
	})
}

// Standing holds follow a stable ID across restore. The live release must
// not end holds that the inventory omits for a different namespace or tool.
func (t *workspaceClaimTx) checkVisibleOpenings(ctx context.Context, p *preparedWorkspaceRelease) error {
	rows, err := t.q.ListOpenUnitHolds(ctx, db.ListOpenUnitHoldsParams{
		Namespace: t.fence.Namespace.String(), UnitIds: []string{t.ws.String()},
	})
	if err != nil {
		return fmt.Errorf("check inventory openings for release: %w", err)
	}
	if len(rows) != len(p.ends) {
		return changehold.ErrChanged
	}
	for i := range rows {
		if rows[i].Tool != workspace.InventoryTool || rows[i].Name != p.workspace.Ref.Name.String() {
			return changehold.ErrChanged
		}
	}

	return nil
}

func (t *workspaceClaimTx) checkHoldFence(
	ctx context.Context, p *preparedWorkspaceRelease, f *unlockedHoldFence,
) error {
	if p.workspace.Revision != f.revision || p.workspace.Lock.Locked() {
		return workspace.ErrConcurrentModification
	}
	row, err := t.q.GetCurrentStateVersion(ctx, t.ws.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return workspace.ErrNoState
	}
	if err != nil {
		return fmt.Errorf("read current state for release: %w", err)
	}
	if row.ID != f.current.String() {
		return workspace.ErrConcurrentModification
	}
	current, err := stateFromRow(row)
	if err != nil {
		return err
	}
	pending, err := t.q.GetStateVersion(ctx, f.version.ID.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return workspace.ErrUploadDenied
	}
	if err != nil {
		return fmt.Errorf("read staged release fence: %w", err)
	}
	staged, err := stateFromRow(pending)
	if err != nil {
		return err
	}

	return codec.CheckHoldFence(&current, &staged, &f.version, p.entry.Subject)
}

func (t *workspaceClaimTx) commitHoldFence(
	ctx context.Context, pub publicationTx, p *preparedWorkspaceRelease, f *unlockedHoldFence,
) error {
	p.entry.Version = strconv.FormatInt(f.version.Serial, 10)
	if err := checkFencedEntry(t.fence, p.entry); err != nil {
		return err
	}
	for i := range p.ends {
		if err := endOpenHold(ctx, t.q, &p.ends[i]); err != nil {
			return err
		}
	}
	if err := pub.fenceUnlockedInTx(ctx, p.workspace, f.version, f.current); err != nil {
		return err
	}
	// WithClaims already holds the namespace audit lock. Append after
	// publication in the same order as FenceAndUnlock.
	if _, err := appendAuditEntry(ctx, t.locked, p.entry); err != nil {
		return fmt.Errorf("append release audit entry: %w", err)
	}

	return nil
}
