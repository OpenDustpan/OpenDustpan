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

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/store/storetest"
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

// TestPoolCloserWaitsForACanceledTransaction proves that a close returns
// after the rollback of a canceled transaction ended.
func TestPoolCloserWaitsForACanceledTransaction(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		s := busyStore(t, "", release)

		time.AfterFunc(time.Second, func() { close(release) })

		if err := s.Close(); err != nil {
			t.Errorf("Close = %v, want nil", err)
		}

		if n := s.conn.Stats().OpenConnections; n != 0 {
			t.Errorf("%d connections open after Close", n)
		}
	})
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

		// The retry waits for the pool that the first swap closed.
		if err := s.swapDatabaseLocked(t.Context(), temp); !errors.Is(err, errConnectionsOpen) {
			t.Errorf("second swap = %v, want %v", err, errConnectionsOpen)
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

// stuckPool returns a closed pool with one connection that stays open until
// the end of the test.
func stuckPool(t *testing.T) *sql.DB {
	t.Helper()

	pool := sql.OpenDB(fakeReadConnector{conn: slowConn{release: nil, closed: &atomic.Bool{}}})

	held, err := pool.Conn(t.Context())
	if err != nil {
		t.Fatalf("hold a connection: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := held.Close(); closeErr != nil {
			t.Errorf("release the connection: %v", closeErr)
		}
	})

	if err = pool.Close(); err != nil {
		t.Fatalf("close the pool of the held connection: %v", err)
	}

	return pool
}

// TestRestoreClosesItsConnectionsThroughTheCloser proves that the first pass
// and the fence of a swap, which attach the live database to a connection of
// their own, close it through the closer of the store: each reports a pool
// that stays open.
func TestRestoreClosesItsConnectionsThroughTheCloser(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		// arm calls block before the step that the case tests.
		arm func(t *testing.T, s *Store, block func())
	}{
		{"the first pass", func(t *testing.T, s *Store, block func()) {
			t.Helper()
			block()

			s.swapBeforeLockHook = func(context.Context) { t.Error("the swap went on after the first pass") }
		}},
		{"the fence", func(_ *testing.T, s *Store, block func()) { s.swapBeforeLockHook = func(context.Context) { block() } }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := openSwapStore(t)
			staged := storetest.StageRestoreArea(t, s)
			live := s.conn

			stuck := stuckPool(t)

			tt.arm(t, s, func() { s.closer.limit, s.closer.closing = time.Millisecond, []*sql.DB{stuck} })

			_, err := s.ApplyRestoreArea(t.Context(), staged.Swap, staged.Area, backup.PlainSwap(false))
			if !errors.Is(err, errConnectionsOpen) {
				t.Errorf("swap = %v, want %v", err, errConnectionsOpen)
			}

			// The close of the live database reopens it, so the same pool shows
			// that the step failed and not that close.
			if s.conn != live {
				t.Error("the swap closed the live database")
			}

			s.closer.closing = nil
		})
	}
}
