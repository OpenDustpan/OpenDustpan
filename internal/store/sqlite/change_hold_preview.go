package sqlite

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
)

// ReleaseOpenings implements changeholdsvc.PreviewStore. The ordinary
// inventory read never selects the job ID.
func (s *Store) ReleaseOpenings(
	ctx context.Context,
	target changeholdsvc.PreviewTarget,
) ([]changeholdsvc.ReleaseOpening, error) {
	unit, owner, err := target.Resolve()
	if err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	fence := target.Fence()
	rows, err := s.queries.ListReleaseOpenings(ctx, db.ListReleaseOpeningsParams{
		UnitID: unit.UnitID(), Tool: unit.Tool(), UnitName: unit.UnitName(), OwnerID: string(owner),
		Namespace: fence.Namespace.String(), FailoverVersion: fence.FailoverVersion,
	})
	if err != nil {
		return nil, fmt.Errorf("select release preview: %w", err)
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
