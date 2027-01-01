package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// releaseDeletedStackHolds accepts only a separately authorized deleted
// inventory entry. Never fall back to this path from a live stack release.
func (s *Store) releaseDeletedStackHolds(
	ctx context.Context, in *changehold.Release, owner namespace.ID, deletedAt time.Time,
) error {
	ref, err := in.StackTarget()
	if err != nil {
		return err
	}
	if _, parseErr := namespace.ParseID(owner.String()); parseErr != nil || deletedAt.IsZero() {
		return stack.ErrNotFound
	}
	target := db.LockDeletedStackForHoldReleaseParams{
		StackID: in.Unit.UnitID(), Namespace: ref.Namespace.String(), NamespaceID: owner.String(),
		OriginalName: in.Unit.UnitName(), DeletedAtMs: deletedAt.UnixMilli(),
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inFencedTx(ctx, in.Fence, func(q *db.Queries) error {
		if fenceErr := checkNamespaceFence(ctx, q, in.Fence); fenceErr != nil {
			return fenceErr
		}
		p, prepareErr := prepareDeletedStackHolds(ctx, q, in, ref, target)
		if prepareErr != nil {
			return prepareErr
		}

		if commitErr := commitStackEnds(ctx, q, p); commitErr != nil {
			return commitErr
		}
		return finishCompletion(ctx, q, nil)
	})
}

// The namespace and stack locks keep the deleted identity stable through
// the audit append. Check every update, including unstarted ones.
func prepareDeletedStackHolds(
	ctx context.Context,
	q *db.Queries,
	in *changehold.Release,
	ref stack.Ref,
	target db.LockDeletedStackForHoldReleaseParams,
) (*changehold.StackRelease, error) {
	row, err := q.LockDeletedStackForHoldRelease(ctx, target)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, stack.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("lock deleted stack for hold release: %w", err)
	}
	if historyErr := checkDeletedStackHistory(ctx, q, row.ID, ref); historyErr != nil {
		return nil, historyErr
	}
	now, err := databaseNow(ctx, q)
	if err != nil {
		return nil, err
	}
	rows, err := standingHolds(ctx, q, row.ID, now)
	if err != nil {
		return nil, err
	}
	var locked stack.Stack
	locked.ID, locked.Ref = stack.ID(row.ID), ref
	files, err := recoveryFilesForHolds(ctx, q, in.Fence.Namespace.String(), rows)
	if err != nil {
		return nil, err
	}
	p, err := in.PrepareStackWithRecovery(&locked, changehold.StackReleaseInput{
		Active: nil, Rows: rows, Current: in.Fence, Now: now, Files: files,
	})
	if err != nil {
		return nil, err
	}
	if int64(len(p.Ends)) != row.VisibleHolds {
		return nil, changehold.ErrChanged
	}
	if claimErr := checkDeletedStackClaims(rows); claimErr != nil {
		return nil, claimErr
	}
	if auditErr := checkFencedEntry(in.Fence, p.Entry); auditErr != nil {
		return nil, auditErr
	}

	return p, nil
}

func checkDeletedStackClaims(rows []changehold.Row) error {
	for i := range rows {
		lease := rows[i].Lease
		if rows[i].HasClaim || lease.Token != 0 || (!lease.Until.IsZero() && !lease.Until.Equal(time.UnixMilli(0))) {
			return changehold.ErrInUse
		}
	}
	return nil
}

func checkDeletedStackHistory(ctx context.Context, q *db.Queries, id string, ref stack.Ref) error {
	page := db.DeletedHoldUpdatesParams{StackID: id, AfterID: ""}
	for {
		rows, err := q.DeletedHoldUpdates(ctx, page)
		if err != nil {
			return fmt.Errorf("read deleted stack updates: %w", err)
		}
		if len(rows) == 0 {
			return nil
		}
		for i := range rows {
			u, decodeErr := codec.FromUpdateRow(fromUpdateRow(db.ActiveUpdateRow(rows[i]), 0), ref)
			if decodeErr != nil || !codec.TerminalStackHistory(&u) {
				return stack.ErrNotFound
			}
		}
		page.AfterID = rows[len(rows)-1].ID
	}
}
