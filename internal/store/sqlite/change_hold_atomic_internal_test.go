package sqlite

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func (s *Store) HoldCommitFaultForTest(t *testing.T, on bool) {
	t.Helper()
	if on {
		armAuditFault(t, s)
	} else {
		disarmAuditFault(t, s)
	}
}

func (s *Store) CommitHoldForTest(
	ctx context.Context, in *changehold.Release, before workspace.Workspace,
	expected workspace.StateVersionID, sv workspace.StateVersion,
) error {
	return s.releaseUnlockedHolds(ctx, in, &unlockedHoldFence{
		revision: before.Revision, current: expected, version: sv,
	})
}
