package postgres

import (
	"context"

	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

var _ changeholdsvc.CommitStore = (*Store)(nil)

// CommitWorkspaceHolds consumes a release issued for a visible workspace.
func (s *Store) CommitWorkspaceHolds(
	ctx context.Context,
	grant *changeholdsvc.Authorization,
	f *changeholdsvc.WorkspaceFence,
) error {
	in, err := grant.Take()
	if err != nil {
		return err
	}
	if f == nil || in.Unit.Tool() != workspace.InventoryTool {
		return identity.ErrDenied
	}
	if f.Candidate.ID == "" {
		if f.Before != f.After {
			return identity.ErrDenied
		}
		if f.Expect != "" {
			return s.releaseEncryptedWorkspaceHolds(ctx, in, f.Before, f.Expect)
		}
		return s.releaseWorkspaceHoldsWithoutState(ctx, in, f.Before)
	}
	if f.Expect == "" {
		return identity.ErrDenied
	}
	return s.releaseWorkspaceHolds(ctx, in, &workspaceHoldFence{
		before: f.Before, after: f.After, current: f.Expect, version: f.Candidate,
	})
}

// CommitStackHolds consumes a release issued for a visible stack.
func (s *Store) CommitStackHolds(ctx context.Context, grant *changeholdsvc.Authorization) error {
	in, err := grant.Take()
	if err != nil {
		return err
	}
	if in.Unit.Tool() != stack.InventoryTool {
		return identity.ErrDenied
	}
	return s.releaseStackHolds(ctx, in)
}
