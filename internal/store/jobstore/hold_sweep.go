package jobstore

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/changehold"
)

var _ changehold.Scanner = (*Store)(nil)

// ListExpiredHolds implements changehold.Scanner. The database supplies the
// time, as it does when a write checks the lease of a standing hold.
func (s *Store) ListExpiredHolds(
	ctx context.Context, after changehold.Key, limit int32,
) ([]changehold.Candidate, error) {
	if limit < 1 || limit > MaxLimit {
		return nil, fmt.Errorf("%w: hold page size must be 1 to %d", changehold.ErrInvalid, MaxLimit)
	}

	var rows []changehold.Candidate

	err := s.run.Read(ctx, func(tx Tx) error {
		now, err := tx.Now(ctx)
		if err != nil {
			return err
		}

		rows, err = tx.ExpiredHolds(ctx, after, limit, now)

		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read expired change holds: %w", err)
	}

	return rows, nil
}
