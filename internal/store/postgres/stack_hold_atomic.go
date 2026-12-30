package postgres

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/stack"
)

// releaseStackHolds ends only the writer proven by prepareStackRelease.
// Keep the stack locked through the update, hold ends and success entry.
func (s *Store) releaseStackHolds(ctx context.Context, in *changehold.Release) error {
	if _, err := in.StackTarget(); err != nil {
		return err
	}

	return s.inSharedAppendTx(ctx, in.Fence, func(locked auditlock.Tx) error {
		q := locked.Queries()
		p, err := prepareStackRelease(ctx, q, in)
		if err != nil {
			return err
		}
		if checkErr := checkStackOpenings(ctx, q, in, p); checkErr != nil {
			return checkErr
		}
		if p.Active == nil {
			return commitStackEnds(ctx, locked, p)
		}
		return finishHeldWriter(ctx, unitStateTx{q: q, locked: locked, logger: s.logger}, in.Unit.UnitID(), p)
	})
}

func finishHeldWriter(ctx context.Context, tx unitStateTx, id string, p *changehold.StackRelease) error {
	canceled, err := cancelHeldWriter(ctx, tx.q, id, p)
	if err != nil {
		return err
	}
	if err := commitStackEnds(ctx, tx.locked, p); err != nil {
		return err
	}

	// The inventory change sequence takes a row lock. Publish last.
	return endMutatingUpdate(ctx, tx, *canceled, id)
}

// The inventory join checks the namespace ID and tool on every opening.
// A restore can keep a hold whose owner no longer matches the live stack.
func checkStackOpenings(ctx context.Context, q *db.Queries, in *changehold.Release, p *changehold.StackRelease) error {
	rows, err := q.ListOpenUnitHolds(ctx, db.ListOpenUnitHoldsParams{
		Namespace: in.Fence.Namespace.String(), UnitIds: []string{in.Unit.UnitID()},
	})
	if err != nil {
		return fmt.Errorf("check stack openings for release: %w", err)
	}
	if len(rows) != len(p.Ends) {
		return changehold.ErrChanged
	}
	for i := range rows {
		if rows[i].UnitID != in.Unit.UnitID() || rows[i].Tool != stack.InventoryTool ||
			rows[i].Name != in.Unit.UnitName() {
			return changehold.ErrChanged
		}
	}

	return checkFencedEntry(in.Fence, p.Entry)
}

// Only the release may cancel under a hold. Use the same revision write,
// journal cleanup and stack publication as saveUpdateTx. The revision write
// locks out further journal appends before we check for pending batches.
func cancelHeldWriter(
	ctx context.Context,
	q *db.Queries,
	id string,
	p *changehold.StackRelease,
) (*stack.Update, error) {
	u, err := p.CanceledUpdate()
	if err != nil {
		return nil, err
	}

	if saveErr := saveUpdate(ctx, q, u, id); saveErr != nil {
		return nil, saveErr
	}
	// A journal with batches needs the blob-backed checkpoint builder.
	// Roll back the cancellation rather than discard any pending state.
	pending, err := q.HasJournalBatches(ctx, db.HasJournalBatchesParams{StackID: id, UpdateID: u.ID.String()})
	if err != nil {
		return nil, fmt.Errorf("check pending journal at release: %w", err)
	}
	if pending {
		return nil, fmt.Errorf("stack checkpoint build pending: %w", stack.ErrUpdateConflict)
	}
	if err := finishJournalEnd(ctx, q, id, u); err != nil {
		return nil, err
	}
	return &u, nil
}

func commitStackEnds(ctx context.Context, locked auditlock.Tx, p *changehold.StackRelease) error {
	q := locked.Queries()
	for i := range p.Ends {
		if err := endOpenHold(ctx, q, &p.Ends[i]); err != nil {
			return err
		}
	}
	if _, err := appendAuditEntry(ctx, locked, p.Entry); err != nil {
		return fmt.Errorf("append stack release audit entry: %w", err)
	}

	return nil
}
