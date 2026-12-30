package sqlite

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func (s *Store) HoldCommitFaultForTest(t *testing.T) func() {
	t.Helper()
	armAuditFault(t, s)

	return func() { disarmAuditFault(t, s) }
}

func (s *Store) CommitHoldForTest(
	ctx context.Context, in *changehold.Release, pair *struct{ Before, After workspace.Workspace },
	expected workspace.StateVersionID, sv workspace.StateVersion,
) error {
	return s.releaseWorkspaceHolds(ctx, in, &workspaceHoldFence{
		before: pair.Before, after: pair.After, current: expected, version: sv,
	})
}

func (s *Store) CommitWithoutStateForTest(
	ctx context.Context,
	in *changehold.Release,
	before workspace.Workspace,
) error {
	return s.releaseWorkspaceHoldsWithoutState(ctx, in, before)
}

func (s *Store) CommitEncryptedForTest(
	ctx context.Context,
	in *changehold.Release,
	before workspace.Workspace,
	expected workspace.StateVersionID,
) error {
	return s.releaseEncryptedWorkspaceHolds(ctx, in, before, expected)
}

func (s *Store) ChangeAuditFaultForTest(t *testing.T) func() {
	t.Helper()
	_, err := s.conn.ExecContext(t.Context(), `CREATE TRIGGER inject_audit_fault BEFORE INSERT ON audit_entries
 WHEN NEW.kind = 'change' BEGIN SELECT RAISE(ABORT, 'injected fault'); END`)
	if err != nil {
		t.Fatal(err)
	}

	return func() { disarmAuditFault(t, s) }
}
