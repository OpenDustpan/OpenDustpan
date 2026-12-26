package workspacetest

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// deleteStore is the part of a store that ForceDelete uses.
type deleteStore interface {
	GetWorkspace(ctx context.Context, ref workspace.Ref) (workspace.Workspace, error)
	CurrentStateVersion(ctx context.Context, id workspace.ID) (workspace.StateVersion, error)
	DeleteWorkspace(
		ctx context.Context, ref workspace.Ref, guard workspace.DeleteGuard, fence namespace.Fence,
		d inventory.Deletion,
	) error
}

// ForceDelete deletes the workspace ref straight in the store, for a test whose
// subject is not the content of the state. It says that the current state holds
// no resources, and does not read it. A missing workspace reaches the store, so
// that the test sees the answer of the store.
func ForceDelete(
	ctx context.Context, s deleteStore, ref workspace.Ref, fence namespace.Fence, d inventory.Deletion,
) error {
	id, current := workspace.ID("missing"), workspace.StateVersionID("")

	w, err := s.GetWorkspace(ctx, ref)

	switch {
	case err == nil:
		id = w.ID

		sv, stateErr := s.CurrentStateVersion(ctx, id)
		if stateErr != nil && !errors.Is(stateErr, workspace.ErrNoState) {
			return fmt.Errorf("current state of %s: %w", ref, stateErr)
		}

		current = sv.ID
	case !errors.Is(err, workspace.ErrNotFound):
		return fmt.Errorf("read workspace %s: %w", ref, err)
	default:
	}

	checked, err := workspace.NewCheckedState(id, current, workspace.ResourcesNone)
	if err != nil {
		return fmt.Errorf("checked state of %s: %w", ref, err)
	}

	guard := workspace.DeleteGuard{State: checked, Mode: workspace.DeleteForced}
	if err := s.DeleteWorkspace(ctx, ref, guard, fence, d); err != nil {
		return fmt.Errorf("delete workspace %s in the store: %w", ref, err)
	}

	return nil
}

// deleter is the part of the service that CheckedDelete uses.
type deleter interface {
	CheckState(ctx context.Context, ref workspace.Ref) (workspace.CheckedState, error)
	ForceDelete(ctx context.Context, ref workspace.Ref, checked workspace.CheckedState, e audit.Entry) error
}

// CheckedDelete deletes the workspace ref as the forced delete of an
// administrator does: it counts the resources, and names the override in the
// entry when the state needs it.
func CheckedDelete(ctx context.Context, s deleter, ref workspace.Ref, e audit.Entry) error {
	checked, err := s.CheckState(ctx, ref)
	if err != nil {
		return fmt.Errorf("count the resources of %s: %w", ref, err)
	}

	if checked.NeedsOverride() {
		e.Action = string(identity.ActionUnitDeleteForced)
	}

	if err := s.ForceDelete(ctx, ref, checked, e); err != nil {
		return fmt.Errorf("force the delete of %s: %w", ref, err)
	}

	return nil
}
