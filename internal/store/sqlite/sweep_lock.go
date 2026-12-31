package sqlite

import (
	"context"

	"opendustpan.org/opendustpan/pkg/inventory"
)

var _ inventory.SweepLocker = (*Store)(nil)

// TryLockSweep implements inventory.SweepLocker. One server process uses a
// SQLite file, and the process guard refuses a second one, so a lock in the
// store is a lock for every sweep on the file.
func (s *Store) TryLockSweep(_ context.Context) (func(context.Context) error, func(), error) {
	if !s.sweepMu.TryLock() {
		return nil, nil, inventory.ErrSweepRunning
	}

	// The lock is in this process, so no connection can lose it.
	return func(context.Context) error { return nil }, s.sweepMu.Unlock, nil
}
