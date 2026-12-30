package changehold

import (
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// DeletedWorkspaceTarget checks the identity supplied by the deleted-unit
// authorization. The transaction still has to match the owner and deletion
// under lock. A live-unit authorization is never a fallback for this lookup.
func (r *Release) DeletedWorkspaceTarget(owner namespace.ID, deletedAt time.Time) (workspace.ID, error) {
	if r == nil || !r.Unit.IsUnit() || r.Unit.Tool() != workspace.InventoryTool ||
		r.Unit.Namespace() != r.Fence.Namespace || !KnownUnitID(r.Unit.UnitID()) || deletedAt.IsZero() {
		return "", workspace.ErrNotFound
	}
	if _, err := namespace.ParseID(owner.String()); err != nil {
		return "", workspace.ErrNotFound
	}
	if _, err := workspace.ParseName(r.Unit.UnitName()); err != nil {
		return "", workspace.ErrNotFound
	}

	return workspace.ID(r.Unit.UnitID()), nil
}
