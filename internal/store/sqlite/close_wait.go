package sqlite

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// connCloseLimit is the longest time that one close waits for the
// connections. It is longer than the busy timeout, the longest wait of one
// statement for a lock of the database.
const connCloseLimit = 15 * time.Second

// connClosePoll is the time between two reads of the open connections.
const connClosePoll = time.Millisecond

// errConnectionsOpen reports connections that stayed open after the close of
// their pool.
var errConnectionsOpen = errors.New("database connections are still open")

// poolCloser closes connection pools of one database file. It keeps each pool
// until all its connections closed, so a pool whose close reached the limit
// also stops the next close: a second try of a swap cannot forget it. The
// zero value is ready to use.
type poolCloser struct {
	mu sync.Mutex
	// limit is the longest wait of one close. 0 gives connCloseLimit. Only a
	// test sets it.
	limit time.Duration
	// closing holds the closed pools with connections that may be open.
	closing []*sql.DB
}

// close closes conn and waits until each connection of conn and of the
// earlier pools closed, at most for the limit. Close of database/sql
// closes the idle connections only. A connection in use closes when its user
// gives it back. After the end of a context, a goroutine of database/sql does
// that: the method that ran the transaction can return before the rollback
// ends. Until then SQLite can write its files.
//
// Defense in depth: the lock of the store makes Close wait for the methods.
// This wait stays because the lock does not cover the rollback of a canceled
// transaction, and it does not rely on each method to take the lock.
func (c *poolCloser) close(conn *sql.DB) error {
	c.mu.Lock()
	c.closing = append(c.closing, conn)
	c.mu.Unlock()

	var closeErr error
	if err := conn.Close(); err != nil {
		closeErr = fmt.Errorf("close the connections: %w", err)
	}

	return errors.Join(closeErr, c.wait())
}

// wait waits until no connection of the closing pools is open.
func (c *poolCloser) wait() error {
	if c.open() == 0 {
		return nil
	}

	limit := cmp.Or(c.limit, connCloseLimit)

	end := time.NewTimer(limit)
	defer end.Stop()

	poll := time.NewTicker(connClosePoll)
	defer poll.Stop()

	for {
		select {
		case <-poll.C:
			if c.open() == 0 {
				return nil
			}
		case <-end.C:
			if n := c.open(); n > 0 {
				return fmt.Errorf("%w after %s: %d", errConnectionsOpen, limit, n)
			}

			return nil
		}
	}
}

// open returns the count of the open connections of the closing pools, and
// drops each pool that has none.
func (c *poolCloser) open() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	total := 0
	c.closing = slices.DeleteFunc(c.closing, func(conn *sql.DB) bool {
		n := conn.Stats().OpenConnections
		total += n

		return n == 0
	})

	return total
}

// errStoreClosed refuses a call that starts after Close started, and is the
// error of a call that Close ended.
var errStoreClosed = errors.New("the store is closed")

// errCallsRunning reports calls that did not end after Close ended their
// context.
var errCallsRunning = errors.New("backup or restore calls still run")

// fileWork counts the calls that write or remove files beside the database
// and do not hold the lock of the store for all of that time: an export, and
// the stage, the swap and the cleanup of a restore. They must not hold it,
// because the source or the target of their data can read the store. The zero
// value is ready to use.
type fileWork struct {
	mu sync.Mutex
	// limit is the longest wait of stop. 0 gives connCloseLimit. Only a test
	// sets it.
	limit   time.Duration
	cancels map[int]context.CancelCauseFunc
	next    int
	// idle is nil until stop. It closes when the last call returned.
	idle chan struct{}
}

// run runs call, which removes its files before it returns. The context of
// call ends when the store closes. When that made call fail, run returns
// errStoreClosed and not the error of call: a read that stopped can look like
// a corrupt backup.
func (w *fileWork) run(ctx context.Context, call func(ctx context.Context) error) error {
	work, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	id, err := w.add(cancel)
	if err != nil {
		return err
	}
	defer w.remove(id)

	err = call(work)
	if err != nil && errors.Is(context.Cause(work), errStoreClosed) {
		return fmt.Errorf("%w: the call stopped: %s", errStoreClosed, err.Error())
	}

	return err
}

// add counts one call, or refuses it after stop.
func (w *fileWork) add(cancel context.CancelCauseFunc) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.idle != nil {
		return 0, errStoreClosed
	}

	if w.cancels == nil {
		w.cancels = make(map[int]context.CancelCauseFunc)
	}

	w.next++
	w.cancels[w.next] = cancel

	return w.next, nil
}

// remove ends the count of the call id.
func (w *fileWork) remove(id int) {
	w.mu.Lock()
	defer w.mu.Unlock()

	delete(w.cancels, id)

	if w.idle != nil && len(w.cancels) == 0 {
		close(w.idle)
	}
}

// stop refuses each new call, ends the context of the running calls and waits
// until they returned, at most for the limit. The target of an export and the
// source of a stage do not get that context, so a stalled one can hold its
// call for longer.
func (w *fileWork) stop() error {
	idle := w.end()

	limit := cmp.Or(w.limit, connCloseLimit)

	timer := time.NewTimer(limit)
	defer timer.Stop()

	select {
	case <-idle:
		return nil
	case <-timer.C:
		return fmt.Errorf("%w after %s", errCallsRunning, limit)
	}
}

// end refuses each new call and ends the context of the running calls. The
// returned channel closes when all returned.
func (w *fileWork) end() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.idle == nil {
		w.idle = make(chan struct{})

		if len(w.cancels) == 0 {
			close(w.idle)
		}
	}

	for _, cancel := range w.cancels {
		cancel(errStoreClosed)
	}

	return w.idle
}
