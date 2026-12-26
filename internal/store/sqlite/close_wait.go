package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// connCloseLimit is the longest time that closeAndWait waits for the
// connections. It is longer than the busy timeout, the longest wait of one
// statement for a lock of the database.
const connCloseLimit = 15 * time.Second

// connClosePoll is the time between two reads of the open connections.
const connClosePoll = time.Millisecond

// errConnectionsOpen reports connections that stayed open after the close of
// their pool.
var errConnectionsOpen = errors.New("database connections are still open")

// closeAndWait closes conn and waits until each of its connections closed, at
// most for limit. Close of database/sql closes the idle connections only. A
// connection in use closes when its user gives it back. After the end of a
// context, a goroutine of database/sql does that: the method that ran the
// transaction can return before the rollback ends. Until then SQLite can
// write its files.
//
// Defense in depth: the lock of the store makes Close wait for the methods.
// This wait stays because the lock does not cover the rollback of a canceled
// transaction, and it does not rely on each method to take the lock.
func closeAndWait(conn *sql.DB, limit time.Duration) error {
	if err := conn.Close(); err != nil {
		return fmt.Errorf("close the connections: %w", err)
	}

	if conn.Stats().OpenConnections == 0 {
		return nil
	}

	end := time.NewTimer(limit)
	defer end.Stop()

	poll := time.NewTicker(connClosePoll)
	defer poll.Stop()

	for {
		select {
		case <-poll.C:
			if conn.Stats().OpenConnections == 0 {
				return nil
			}
		case <-end.C:
			if n := conn.Stats().OpenConnections; n > 0 {
				return fmt.Errorf("%w after %s: %d", errConnectionsOpen, limit, n)
			}

			return nil
		}
	}
}
