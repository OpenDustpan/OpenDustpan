package postgres

import (
	"context"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/stack"
)

// releaseHeldJournal is only for an authorized release whose writer left
// pending batches. Never hold a transaction or store mutex during replay.
func (s *Store) releaseHeldJournal(ctx context.Context, in *changehold.Release, cfg *stack.UpdatesConfig) error {
	if _, err := in.StackTarget(); err != nil {
		return err
	}
	var snapshot *changehold.StackReplay
	err := s.inSharedAppendTx(ctx, in.Fence, func(tx auditlock.Tx) error {
		q := tx.Queries()
		var readErr error
		snapshot, readErr = readStackReplay(ctx, q, in)
		return readErr
	})
	if err != nil {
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
