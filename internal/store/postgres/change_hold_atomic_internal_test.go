package postgres

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func (s *Store) HoldCommitFaultForTest(t *testing.T) func() {
	t.Helper()
	armHousekeepingAuditFault(t, s)

	return func() { disarmHousekeepingAuditFault(t, s) }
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
	execHousekeepingSQL(t, s, `CREATE FUNCTION hk_audit_fault() RETURNS trigger LANGUAGE plpgsql AS
    $$ BEGIN RAISE EXCEPTION 'injected fault'; END $$;
    CREATE TRIGGER hk_audit_fault BEFORE INSERT ON audit_entries
    FOR EACH ROW WHEN (NEW.kind = 'change') EXECUTE FUNCTION hk_audit_fault()`)

	return func() { disarmHousekeepingAuditFault(t, s) }
}
