package postgres

import (
	"context"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func (s *Store) CommitDeletedForTest(
	ctx context.Context,
	in *changehold.Release,
	owner namespace.ID,
	deletedAt time.Time,
) error {
	var snapshot changeholdsvc.DeletedSnapshot
	snapshot.Release, snapshot.Owner, snapshot.Deleted = in, owner, deletedAt
	return s.releaseDeletedWorkspaceHolds(ctx, &snapshot)
}

func (s *Store) DeletedFinalForTest(ctx context.Context, ns namespace.Name, id string) (job.FinalVersion, bool, error) {
	return s.Jobs().FinalVersion(ctx, ns, id)
}
