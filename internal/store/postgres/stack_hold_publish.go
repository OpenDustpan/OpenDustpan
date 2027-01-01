package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/stack"
)

// publishHeldStack only returns cleanup keys after a successful commit.
// The scoped writer takes the backup delete lease for each key.
func (s *Store) publishHeldStack(
	ctx context.Context,
	in *changehold.Release,
	staged *changehold.StagedReplay,
) ([]blob.Key, error) {
	if _, err := in.StackTarget(); err != nil {
		return nil, err
	}

	var keys []blob.Key
	err := s.inSharedAppendTx(ctx, in.Fence, func(locked auditlock.Tx) error {
		q := locked.Queries()
		p, err := prepareStackRelease(ctx, locked, in)
		if err != nil {
			return err
		}
		current, err := lockedStackReplay(ctx, q, in, p)
		if err != nil {
			return err
		}
		cp, size, err := staged.Checkpoint(current)
		if err != nil {
			return err
		}
		tx := unitStateTx{q: q, locked: locked, logger: s.logger}
		keys, err = s.writeHeldReplay(ctx, tx, current.StackID, cp, size)
		if err != nil {
			return err
		}
		if finishErr := finishHeldWriter(ctx, tx, current.StackID.String(), p); finishErr != nil {
			return finishErr
		}
		// Ending the holds and publishing inventory may wait on locks.
		if attemptErr := checkAttempt(ctx, q, cp.AttemptStartedAt); attemptErr != nil {
			return attemptErr
		}
		return finishCompletion(ctx, q, nil)
	})
	if err != nil {
		return nil, err
	}
	return keys, nil
}

// Reuse the built-checkpoint guards, including the refusal of an ordinary
// Pulumi cancel. A pending replay cannot replace a finished checkpoint.
func (s *Store) writeHeldReplay(
	ctx context.Context,
	tx unitStateTx,
	id stack.ID,
	cp stack.Checkpoint,
	size int64,
) ([]blob.Key, error) {
	placed, err := placedStackIDFor(ctx, tx.q, cp.Ref)
	if err != nil {
		return nil, err
	}
	if placed != id.String() {
		return nil, stack.ErrNotFound
	}
	_, err = tx.q.GetCheckpointByUpdate(
		ctx,
		db.GetCheckpointByUpdateParams{StackID: placed, UpdateID: cp.Update.String()},
	)
	if err == nil {
		return nil, stack.ErrCheckpointConflict
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("read checkpoint before held replay: %w", err)
	}
	row, err := codec.ToCheckpointRow(cp, id)
	if err != nil {
		return nil, err
	}
	// The attempt retained the size instead of the deployment bytes.
	row.Size = size
	known, err := s.writeBuiltCheckpoint(ctx, tx, cp, placed, row)
	if err != nil {
		return nil, err
	}
	if known {
		return nil, stack.ErrCheckpointConflict
	}
	return closeAndRemove(ctx, tx.q, placed, cp.Update)
}
