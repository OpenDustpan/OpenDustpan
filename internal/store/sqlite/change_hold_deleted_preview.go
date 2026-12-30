package sqlite

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/inventory"
)

var _ changeholdsvc.DeletedPreviewStore = (*Store)(nil)

// DeletedReleaseOpenings binds the read grant to the physical deletion and
// its inventory record. A stale grant is indistinguishable from a miss.
func (s *Store) DeletedReleaseOpenings(
	ctx context.Context,
	target changeholdsvc.DeletedPreviewTarget,
) ([]changeholdsvc.ReleaseOpening, error) {
	checked, err := target.Take()
	if err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	unit := checked.Unit
	rows, err := s.queries.ListDeletedReleaseOpenings(ctx, db.ListDeletedReleaseOpeningsParams{
		UnitID:          unit.UnitID(),
		Tool:            unit.Tool(),
		UnitName:        unit.UnitName(),
		OwnerID:         checked.Owner.String(),
		Namespace:       checked.Fence.Namespace.String(),
		FailoverVersion: checked.Fence.FailoverVersion,
		DeletedAtMs:     checked.DeletedAt.UnixMilli(),
	})
	if err != nil {
		return nil, fmt.Errorf("read deleted openings: %w", err)
	}
	if len(rows) == 0 {
		return nil, inventory.ErrUnitNotFound
	}
	if len(rows) == 1 && !rows[0].OpenedAtMs.Valid {
		return []changeholdsvc.ReleaseOpening{}, nil
	}
	out := make([]changeholdsvc.ReleaseOpening, len(rows))
	for i, r := range rows {
		out[i] = changeholdsvc.ReleaseOpening{
			Job:      r.JobID,
			Reason:   changehold.OpenCode(r.OpenCode),
			OpenedAt: holdTime(r.OpenedAtMs),
		}
	}
	return out, nil
}
