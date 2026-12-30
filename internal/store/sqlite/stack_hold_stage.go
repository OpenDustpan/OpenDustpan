package sqlite

import (
	"context"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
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
	s.mu.RLock()
	err := s.inFencedTx(ctx, in.Fence, func(q *db.Queries) error {
		var readErr error
		snapshot, readErr = readStackReplay(ctx, q, in)
		return readErr
	})
	s.mu.RUnlock()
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
