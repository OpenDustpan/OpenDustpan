package sqlite

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

var _ workspace.StateOwners = (*Store)(nil)

// ListStateOwners implements workspace.StateOwners.
func (s *Store) ListStateOwners(ctx context.Context, ids []workspace.ID) ([]workspace.StateOwner, error) {
	if len(ids) == 0 {
		return []workspace.StateOwner{}, nil
	}

	encoded, err := idsJSON(ids)
	if err != nil {
		return nil, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.queries.ListStateOwners(ctx, encoded)
	if err != nil {
		return nil, fmt.Errorf("select the workspaces of state versions: %w", err)
	}

	out := make([]workspace.StateOwner, 0, len(rows))

	for i := range rows {
		out = append(out, workspace.StateOwner{
			ID:          workspace.ID(rows[i].ID),
			Namespace:   namespace.Name(rows[i].Namespace),
			NamespaceID: namespace.ID(rows[i].NamespaceID),
			Name:        workspace.Name(rows[i].Name),
			Deleted:     rows[i].Deleted != 0,
		})
	}

	return out, nil
}
