package postgres

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// releaseEncryptedWorkspaceHolds uses only the stored encryption flag. No
// state body, plaintext fence or caller-provided override enters this path.
func (s *Store) releaseEncryptedWorkspaceHolds(
	ctx context.Context, in *changehold.Release, before workspace.Workspace, expected workspace.StateVersionID,
) error {
	if expected == "" {
		return workspace.ErrUploadDenied
	}

	return s.publishWorkspaceHolds(
		ctx,
		in,
		before,
		func(t *workspaceClaimTx, pub publicationTx, p *preparedWorkspaceRelease) error {
			if err := t.checkEncryptedRelease(ctx, pub, expected); err != nil {
				return err
			}

			if err := t.appendHoldOverride(ctx, p); err != nil {
				return err
			}
			return t.commitUnfencedHolds(ctx, pub, p)
		},
	)
}

func (t *workspaceClaimTx) checkEncryptedRelease(
	ctx context.Context, pub publicationTx, expected workspace.StateVersionID,
) error {
	stored, err := pub.workspace(ctx, t.ws.String())
	if err != nil {
		return err
	}
	return t.checkEncryptedParent(ctx, stored, expected)
}

func (t *workspaceClaimTx) checkEncryptedParent(
	ctx context.Context,
	stored db.Workspace,
	expected workspace.StateVersionID,
) error {
	if stored.CurrentStateVersionID != expected.String() {
		return workspace.ErrConcurrentModification
	}

	row, err := t.q.GetCurrentStateVersion(ctx, t.ws.String())
	if err != nil {
		return fmt.Errorf("check encrypted state for release: %w", err)
	}
	if row.ID != expected.String() || row.WorkspaceID != t.ws.String() ||
		row.Status != string(workspace.StatusFinalized) {
		return workspace.ErrConcurrentModification
	}
	if !row.ClientEncrypted.Valid {
		return workspace.ErrStateBitUnknown
	}
	if !row.ClientEncrypted.Bool {
		return workspace.ErrUploadDenied
	}

	err = checkForcedSwitches(ctx, t.q, stored)
	if errors.Is(err, workspace.ErrOverrideRefused) {
		return workspace.ErrClientEncrypted
	}

	return err
}

func (t *workspaceClaimTx) appendHoldOverride(ctx context.Context, p *preparedWorkspaceRelease) error {
	// ADR 239 keeps the override entry in addition to the change entry.
	// Both derive from the same authorized person and locked read. There
	// is no new serial to report on an unfenced release.
	override := p.entry
	override.Kind, override.Changes = audit.KindOverride, nil
	if err := checkFencedEntry(t.fence, override); err != nil {
		return err
	}
	if _, err := appendAuditEntry(ctx, t.locked, override); err != nil {
		return fmt.Errorf("append encrypted release override: %w", err)
	}

	return nil
}
