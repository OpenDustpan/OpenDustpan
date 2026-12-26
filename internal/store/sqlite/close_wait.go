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

// errStoreClosed refuses a call that starts after Close started.
var errStoreClosed = errors.New("the store is closed")

// fileWork counts the calls that write files beside the database and do not
// hold the lock of the store for all of that time: an export, the stage of a
// backup and the swap of a restore. They must not hold it, because the source
// or the target of their data can read the store. The zero value is ready to
// use.
type fileWork struct {
	mu      sync.Mutex
	running sync.WaitGroup
	cancels map[int]context.CancelFunc
	next    int
	stopped bool
}

// begin starts one call. The returned context ends when the store closes. The
// caller calls the returned function after it removed its files.
func (w *fileWork) begin(ctx context.Context) (context.Context, func(), error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.stopped {
		return nil, nil, errStoreClosed
	}

	work, cancel := context.WithCancel(ctx)
	id := w.next
	w.next++

	if w.cancels == nil {
		w.cancels = make(map[int]context.CancelFunc)
	}

	w.cancels[id] = cancel
	w.running.Add(1)

	return work, func() {
		cancel()

		w.mu.Lock()
		delete(w.cancels, id)
		w.mu.Unlock()

		w.running.Done()
	}, nil
}

// stop refuses each new call, ends the context of the running calls and waits
// until they returned.
func (w *fileWork) stop() {
	w.mu.Lock()
	w.stopped = true

	for _, cancel := range w.cancels {
		cancel()
	}

	w.mu.Unlock()
	w.running.Wait()
}
