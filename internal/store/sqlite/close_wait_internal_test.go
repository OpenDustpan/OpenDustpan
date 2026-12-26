package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// slowConn is a connection whose rollback waits for release.
type slowConn struct {
	release chan struct{}
	closed  *atomic.Bool
}

func (c slowConn) Prepare(string) (driver.Stmt, error) { return nil, errFakeStatement }
func (c slowConn) Begin() (driver.Tx, error)           { return slowTx(c), nil }

func (c slowConn) Close() error {
	c.closed.Store(true)

	return nil
}

// slowTx is the transaction of a slowConn.
type slowTx slowConn

func (slowTx) Commit() error { return nil }

func (t slowTx) Rollback() error {
	<-t.release

	return nil
}

// TestCloseAndWaitWaitsForACanceledTransaction proves that closeAndWait
// returns after the rollback of a canceled transaction ended, and that it
// gives an error at its limit.
func TestCloseAndWaitWaitsForACanceledTransaction(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name    string
		release time.Duration
		want    error
	}{
		{"the rollback ends before the limit", time.Second, nil},
		{"the rollback does not end before the limit", time.Hour, errConnectionsOpen},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				c := slowConn{release: make(chan struct{}), closed: &atomic.Bool{}}
				conn := sql.OpenDB(fakeReadConnector{conn: c})
				ctx, cancel := context.WithCancel(t.Context())

				if _, err := conn.BeginTx(ctx, nil); err != nil {
					t.Fatalf("begin: %v", err)
				}

				cancel()
				synctest.Wait()
				time.AfterFunc(tt.release, func() { close(c.release) })

				err := closeAndWait(conn, time.Minute)
				if !errors.Is(err, tt.want) {
					t.Errorf("closeAndWait = %v, want %v", err, tt.want)
				}

				if got, want := c.closed.Load(), tt.want == nil; got != want {
					t.Errorf("connection closed = %t, want %t", got, want)
				}

				<-c.release
				synctest.Wait()
			})
		})
	}
}

// busyStore returns a store at path with one connection that rolls back a
// canceled transaction until release closes.
func busyStore(t *testing.T, path string, release chan struct{}) *Store {
	t.Helper()

	conn := sql.OpenDB(fakeReadConnector{conn: slowConn{release: release, closed: &atomic.Bool{}}})
	ctx, cancel := context.WithCancel(t.Context())

	if _, err := conn.BeginTx(ctx, nil); err != nil {
		t.Fatalf("begin: %v", err)
	}

	cancel()
	synctest.Wait()

	return newStore(conn, path, nil)
}

// TestCloseWaitsForTheConnections proves that Close of a store reports a
// connection that does not close.
func TestCloseWaitsForTheConnections(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		s := busyStore(t, "", release)

		if err := s.Close(); !errors.Is(err, errConnectionsOpen) {
			t.Errorf("Close = %v, want %v", err, errConnectionsOpen)
		}

		close(release)
		synctest.Wait()
	})
}

// TestSwapKeepsTheDatabaseWhileAConnectionIsOpen proves that a swap does not
// replace the database file while a connection of the old one is open, and
// that the store stays usable.
func TestSwapKeepsTheDatabaseWhileAConnectionIsOpen(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path, temp := filepath.Join(dir, "dustpan.db"), filepath.Join(dir, "staged.db")

	for _, name := range []string{path, temp} {
		if err := os.WriteFile(name, nil, 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		s := busyStore(t, path, release)

		if err := s.swapDatabaseLocked(t.Context(), temp); !errors.Is(err, errConnectionsOpen) {
			t.Errorf("swap = %v, want %v", err, errConnectionsOpen)
		}

		if _, err := os.Stat(temp); err != nil {
			t.Errorf("the staged file moved: %v", err)
		}

		if err := s.Ping(t.Context()); err != nil {
			t.Errorf("ping after the refused swap: %v", err)
		}

		close(release)

		if err := s.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
}
