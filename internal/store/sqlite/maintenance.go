package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/store/schema"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/pkg/maintenance"
)

var _ maintenance.Store = (*Store)(nil)

// GetState implements maintenance.Store. The migration seeds the one row, so
// a missing row is a server fault: it reports maintenance.ErrUnavailable.
// It maps any driver failure to maintenance.ErrUnavailable without driver
// text, and so it maps a stored value outside the known set: an unknown
// stored value is a server fault, never a bad request, and the value itself
// stays out of the text.
func (s *Store) GetState(ctx context.Context) (maintenance.State, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	raw, err := s.queries.GetInstallationState(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf(
			"select installation state sqlite database: row is missing: %w",
			maintenance.ErrUnavailable,
		)
	}

	if err != nil {
		return "", fmt.Errorf(
			"select installation state sqlite database: %w",
			storeerr.Sentinel(maintenance.ErrUnavailable, err),
		)
	}

	state, err := maintenance.ParseState(raw)
	if err != nil {
		return "", fmt.Errorf(
			"select installation state sqlite database: %w",
			storeerr.Sentinel(maintenance.ErrUnavailable, err),
		)
	}

	return state, nil
}

// SetState implements maintenance.Store. It reports ErrInvalidState for any
// other value. It writes the seeded row only, and reports
// maintenance.ErrUnavailable when the row is missing. It maps any driver
// failure to maintenance.ErrUnavailable without driver text.
func (s *Store) SetState(ctx context.Context, state maintenance.State) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if state != maintenance.StateNormal && state != maintenance.StateMaintenance {
		return fmt.Errorf("%w: %q", maintenance.ErrInvalidState, state)
	}

	var n int64

	unlock, lockErr := s.lockEnter(ctx, state)
	if lockErr != nil {
		return lockErr
	}
	defer unlock()

	err := s.inMinimumTx(ctx, func(q *db.Queries) error {
		if err := clearJournalOnEnter(ctx, q, state); err != nil {
			return err
		}

		var err error

		n, err = q.SetInstallationState(ctx, string(state))

		return err
	})
	if errors.Is(err, schema.ErrBinaryBelowMinimum) {
		return err
	}

	if err != nil {
		return fmt.Errorf(
			"store installation state sqlite database: %w",
			storeerr.Sentinel(maintenance.ErrUnavailable, err),
		)
	}

	if n == 0 {
		return fmt.Errorf("store installation state sqlite database: row is missing: %w", maintenance.ErrUnavailable)
	}

	return nil
}

// SetStateIf implements maintenance.Store. It stores next only when the
// stored state is expected, in one conditional UPDATE in a transaction, and
// reports ErrStateChanged when no row changed. It reports ErrInvalidState
// for any other expected or next value, and maps any driver failure to
// maintenance.ErrUnavailable without driver text.
func (s *Store) SetStateIf(ctx context.Context, expected, next maintenance.State) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	_, err := s.setStateIfWithin(ctx, expected, next, nil)

	return err
}

// EnterMaintenance implements maintenance.Store.
func (s *Store) EnterMaintenance(ctx context.Context) (int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.setStateIfWithin(ctx, maintenance.StateNormal, maintenance.StateMaintenance, nil)
}

// MoveBack implements maintenance.Store. It compares the count of the entries
// in the transaction of the write, so an entry that comes at the same time
// either commits first and stops this move back, or finds normal.
func (s *Store) MoveBack(ctx context.Context, entry int64) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	_, err := s.setStateIfWithin(
		ctx, maintenance.StateMaintenance, maintenance.StateNormal, func(q *db.Queries) error {
			last, err := q.GetMaintenanceEntries(ctx)
			if err != nil {
				return fmt.Errorf("read the entries of maintenance mode sqlite database: %w",
					storeerr.Sentinel(maintenance.ErrUnavailable, err))
			}

			if last != entry {
				return fmt.Errorf("entry %d of maintenance mode is not the last one, %d: %w", entry, last,
					maintenance.ErrStateChanged)
			}

			return nil
		},
	)

	return err
}

// LeaveMaintenance implements maintenance.Store.
func (s *Store) LeaveMaintenance(ctx context.Context) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.leaveWithin(ctx, nil)
}

// leaveWithin runs LeaveMaintenance, and runs within in its transaction as
// setStateIfWithin does. The caller holds the read lock of the store.
func (s *Store) leaveWithin(ctx context.Context, within func(q *db.Queries) error) error {
	_, err := s.setStateIfWithin(
		ctx, maintenance.StateMaintenance, maintenance.StateNormal, func(q *db.Queries) error {
			if within != nil {
				if err := within(q); err != nil {
					return err
				}
			}

			return checkNoChainWait(ctx, q)
		},
	)

	return err
}

// checkNoChainWait returns maintenance.ErrHeld while a change of the audit
// chain waits. A record that it cannot read is maintenance.ErrUnavailable, so
// a leave never ends the maintenance mode of a change that it does not know.
//
// The transaction of q holds the one writer of the database, so the record
// does not change before the commit.
func checkNoChainWait(ctx context.Context, q *db.Queries) error {
	pending, err := q.AuditChainWaits(ctx)
	if err != nil {
		return fmt.Errorf(
			"read audit chain state sqlite database: %w", storeerr.Sentinel(maintenance.ErrUnavailable, err),
		)
	}

	if pending != 0 {
		return maintenance.ErrHeld
	}

	return nil
}

// withinError carries an error of the within function of setStateIfWithin
// past the mapping to maintenance.ErrUnavailable.
type withinError struct {
	err error
}

func (e withinError) Error() string { return e.err.Error() }

func (e withinError) Unwrap() error { return e.err }

// checkStatePair returns ErrInvalidState unless expected and next are known
// states.
func checkStatePair(expected, next maintenance.State) error {
	if expected != maintenance.StateNormal && expected != maintenance.StateMaintenance {
		return fmt.Errorf("%w: expected %q", maintenance.ErrInvalidState, expected)
	}

	if next != maintenance.StateNormal && next != maintenance.StateMaintenance {
		return fmt.Errorf("%w: %q", maintenance.ErrInvalidState, next)
	}

	return nil
}

// setStateIfWithin runs SetStateIf, and runs within in its transaction
// before any change. An error of within rolls back and returns as it is.
// With within, a state that is not expected rolls back too, so the writes of
// within never commit without the state change. The caller holds the read
// lock of the store.
func (s *Store) setStateIfWithin(
	ctx context.Context, expected, next maintenance.State, within func(q *db.Queries) error,
) (int64, error) {
	if err := checkStatePair(expected, next); err != nil {
		return 0, err
	}

	var entry int64

	errChanged := fmt.Errorf("installation state is not %q: %w", expected, maintenance.ErrStateChanged)

	unlock, lockErr := s.lockEnter(ctx, next)
	if lockErr != nil {
		return 0, lockErr
	}
	defer unlock()

	err := s.inMinimumTx(ctx, func(q *db.Queries) error {
		var txErr error

		entry, txErr = setStateIn(ctx, q, expected, next, within)

		return txErr
	})

	switch inner, ok := errors.AsType[withinError](err); {
	case ok:
		return 0, inner.err
	case errors.Is(err, maintenance.ErrStateChanged):
		return 0, errChanged
	case errors.Is(err, maintenance.ErrUnavailable), errors.Is(err, schema.ErrBinaryBelowMinimum):
		return 0, err
	case err != nil:
		return 0, fmt.Errorf(
			"store installation state sqlite database: %w",
			storeerr.Sentinel(maintenance.ErrUnavailable, err),
		)
	default:
		return entry, nil
	}
}

// setStateIn is the transaction of setStateIfWithin on q. It returns the
// number of the last entry, or ErrStateChanged when the state differs.
func setStateIn(
	ctx context.Context, q *db.Queries, expected, next maintenance.State, within func(q *db.Queries) error,
) (int64, error) {
	if within != nil {
		if err := within(q); err != nil {
			return 0, withinError{err: err}
		}
	}

	if err := clearJournalOnEnter(ctx, q, next); err != nil {
		return 0, err
	}

	entry, err := q.SetInstallationStateIf(ctx, db.SetInstallationStateIfParams{
		Next: string(next), Expected: string(expected),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return 0, maintenance.ErrStateChanged
	}

	if err != nil {
		return 0, fmt.Errorf(
			"store installation state sqlite database: %w",
			storeerr.Sentinel(maintenance.ErrUnavailable, err),
		)
	}

	if expected == next {
		return entry, nil
	}

	// The note is about one stay in maintenance mode, and this write starts or
	// ends a stay. The chain sets the note after its own enter.
	if err := q.ClearAuditChainMaintenanceNote(ctx); err != nil {
		return 0, fmt.Errorf(
			"clear the maintenance note of the audit chain sqlite database: %w",
			storeerr.Sentinel(maintenance.ErrUnavailable, err),
		)
	}

	if expected == maintenance.StateMaintenance && next == maintenance.StateNormal {
		if err := refuseUnchecked(ctx, q); err != nil {
			return 0, withinError{err: err}
		}
	}

	return entry, nil
}

// maxEnterWait bounds the wait of an enter of maintenance mode for the
// checked writes in flight. The guide of backup and restore names this value.
const maxEnterWait = 30 * time.Second

// lockEnter holds enterGate exclusive when next is maintenance mode, so that
// the checked writes in flight end and no new one starts until the enter
// ends. It returns the function that releases the gate. It returns
// maintenance.ErrBusy when the writes in flight do not end within
// s.enterWait, and an error for both the context error and
// maintenance.ErrUnavailable when ctx ends during the wait. A move back to
// normal takes no gate: no writer is refused then, and none competes for the
// lock.
func (s *Store) lockEnter(ctx context.Context, next maintenance.State) (func(), error) {
	if next != maintenance.StateMaintenance {
		return func() {}, nil
	}

	wait, cancel := context.WithTimeoutCause(ctx, s.enterWait, maintenance.ErrBusy)
	defer cancel()

	unlock, err := s.enterGate.lock(wait)
	if err == nil {
		return unlock, nil
	}

	if ctx.Err() == nil && errors.Is(context.Cause(wait), maintenance.ErrBusy) {
		return nil, fmt.Errorf("store installation state sqlite database: waited %s: %w", s.enterWait,
			maintenance.ErrBusy)
	}

	return nil, fmt.Errorf("store installation state sqlite database: %w: %w", err, maintenance.ErrUnavailable)
}
