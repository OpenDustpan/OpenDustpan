package postgres

import (
	"context"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func (s *Store) CommitDeletedForTest(
	ctx context.Context,
	in *changehold.Release,
	owner namespace.ID,
	deletedAt time.Time,
) error {
	return s.releaseDeletedWorkspaceHolds(ctx, in, owner, deletedAt)
}
