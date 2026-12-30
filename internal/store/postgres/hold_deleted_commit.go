package postgres

import (
	"context"

	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

var _ changeholdsvc.DeletedCommitStore = (*Store)(nil)

// CommitDeletedHolds consumes a grant for one deleted inventory snapshot.
func (s *Store) CommitDeletedHolds(ctx context.Context, grant *changeholdsvc.DeletedAuthorization) error {
	snapshot, err := grant.Take(ctx)
	if err != nil {
		return err
	}
	switch snapshot.Release.Unit.Tool() {
	case stack.InventoryTool:
		return s.releaseDeletedStackHolds(ctx, snapshot.Release, snapshot.Owner, snapshot.Deleted)
	case workspace.InventoryTool:
		return s.releaseDeletedWorkspaceHolds(ctx, snapshot.Release, snapshot.Owner, snapshot.Deleted)
	default:
		return identity.ErrDenied
	}
}
