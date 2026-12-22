package sqlite

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/session"
)

// onceWrite is one statement on a table of one-use records. It returns how many
// rows it changed.
type onceWrite func(ctx context.Context, q *db.Queries) (int64, error)

// useOnce records one use in one transaction: deleteEnded deletes the ended
// record of the same key, if any, and insert inserts the new one. The insert
// does nothing when a live record exists, so exactly one of any number of
// concurrent calls inserts, and each other call gets session.ErrReplay.
func (s *Store) useOnce(ctx context.Context, deleteEnded, insert onceWrite) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	err := s.inTx(ctx, func(q *db.Queries) error {
		if _, err := deleteEnded(ctx, q); err != nil {
			return fmt.Errorf("delete ended record: %w", err)
		}

		n, err := insert(ctx, q)
		if err != nil {
			return fmt.Errorf("insert record: %w", err)
		}

		if n != 1 {
			return session.ErrReplay
		}

		return nil
	})
	if errors.Is(err, session.ErrReplay) {
		return session.ErrReplay
	}

	return err
}

// pruneOnce runs the prune of a table of one-use records, and returns how many
// records it deleted.
func (s *Store) pruneOnce(ctx context.Context, prune onceWrite) (int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var n int64

	err := s.inTx(ctx, func(q *db.Queries) error {
		var err error

		n, err = prune(ctx, q)

		return err
	})
	if err != nil {
		return 0, err
	}

	return n, nil
}
