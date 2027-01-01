package postgres

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/stack"
)

// releaseStackWithWriter either commits directly or captures pending inputs
// under the same release locks. Never keep locks across blob I/O. The direct
// path rechecks for late batches under the revision write lock.
func (s *Store) releaseStackWithWriter(ctx context.Context, in *changehold.Release, cfg *stack.UpdatesConfig) error {
	if _, err := in.StackTarget(); err != nil {
		return err
	}
	var snapshot *changehold.StackReplay
	err := s.inSharedAppendTx(ctx, in.Fence, func(tx auditlock.Tx) error {
		q := tx.Queries()
		p, err := prepareStackRelease(ctx, tx, in)
		if err != nil {
			return err
		}
		pending, err := heldJournalPending(ctx, q, in.Unit.UnitID(), p.Active, cfg)
		if err != nil {
			return err
		}
		if pending {
			snapshot, err = lockedStackReplay(ctx, q, in, p)
			return err
		}
		direct := unitStateTx{q: q, locked: tx, logger: s.logger}
		return commitDirectStackRelease(ctx, direct, in, p)
	})
	if err != nil || snapshot == nil {
		return err
	}
	return changeholdsvc.PublishHeldJournal(
		ctx,
		cfg,
		snapshot,
		func(ctx context.Context, staged *changehold.StagedReplay) ([]blob.Key, error) {
			return s.publishHeldStack(ctx, in, staged)
		},
	)
}

func heldJournalPending(
	ctx context.Context,
	q *db.Queries,
	id string,
	active *stack.Update,
	cfg *stack.UpdatesConfig,
) (bool, error) {
	if active == nil || cfg == nil || active.JournalVersion < 1 {
		return false, nil
	}
	pending, err := q.HasJournalBatches(ctx, db.HasJournalBatchesParams{StackID: id, UpdateID: active.ID.String()})
	if err != nil {
		return false, fmt.Errorf("check held journal before replay: %w", err)
	}
	return pending, nil
}

// commitDirectStackRelease finishes the request after any writer and
// inventory changes. A staged replay has a separate final attempt check.
func commitDirectStackRelease(
	ctx context.Context,
	tx unitStateTx,
	in *changehold.Release,
	p *changehold.StackRelease,
) error {
	if err := checkStackOpenings(ctx, tx.q, in, p); err != nil {
		return err
	}
	var err error
	if p.Active == nil {
		err = commitStackEnds(ctx, tx.locked, p)
	} else {
		err = finishHeldWriter(ctx, tx, in.Unit.UnitID(), p)
	}
	if err != nil {
		return err
	}
	return finishCompletion(ctx, tx.q, nil)
}
