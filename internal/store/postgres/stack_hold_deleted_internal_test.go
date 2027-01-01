package postgres

import (
	"context"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func (s *Store) CommitDeletedStackForTest(
	ctx context.Context,
	in *changehold.Release,
	owner namespace.ID,
	deletedAt time.Time,
) error {
	return s.releaseDeletedStackHolds(ctx, in, owner, deletedAt)
}
