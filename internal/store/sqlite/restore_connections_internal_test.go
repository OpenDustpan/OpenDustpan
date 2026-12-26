package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// openRestoreFile opens the file at path.
type openRestoreFile func(ctx context.Context, path string) (*sql.DB, error)

// stagedConnections returns the ways to open a staged file of a restore.
func stagedConnections() map[string]openRestoreFile {
	return map[string]openRestoreFile{
		"fence": func(_ context.Context, path string) (*sql.DB, error) {
			return openFencedStaged(path, refuseWide)
		},
		"first pass": func(_ context.Context, path string) (*sql.DB, error) {
			return openStagedFirstPass(path, refuseWide)
		},
		"access tables": openStagedAccess,
	}
}

// openRestoreConnection makes a database and opens it with open. It returns the
// path too.
func openRestoreConnection(t *testing.T, open openRestoreFile) (*sql.DB, string) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "file.db")

	// The connections refuse a file that other users can read.
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("make the new file: %v", err)
	}

	seed, err := openGuarded("file:" + path)
	if err != nil {
		t.Fatalf("open the new file: %v", err)
	}

	if _, err = seed.ExecContext(t.Context(), `CREATE TABLE counts (n INTEGER)`); err != nil {
		t.Fatalf("create the table: %v", err)
	}

	if err = seed.Close(); err != nil {
		t.Fatalf("close the new file: %v", err)
	}

	conn, err := open(t.Context(), path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Logf("close: %v", closeErr)
		}
	})

	return conn, path
}

// TestAnInterruptOfARestoreConnection ends the context of a statement on each
// connection of a backup and a restore. The caller gets the error of the
// context, which the log of a restore keeps.
// Real time: it proves that a real context ends a statement that runs.
func TestAnInterruptOfARestoreConnection(t *testing.T) {
	t.Parallel()

	connections := stagedConnections()
	connections["snapshot"] = openSnapshot

	for name, open := range connections {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			conn, _ := openRestoreConnection(t, open)

			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()

			var n int64

			checkInterrupted(t, conn.QueryRowContext(ctx, endlessCount).Scan(&n), context.DeadlineExceeded)
		})
	}
}

// TestABusyStagedConnection holds the write lock of a staged file. A write on
// another connection gives the error of an unavailable database.
func TestABusyStagedConnection(t *testing.T) {
	t.Parallel()

	for name, open := range stagedConnections() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			conn, path := openRestoreConnection(t, open)
			conn.SetMaxOpenConns(1)

			if _, err := conn.ExecContext(t.Context(), `PRAGMA busy_timeout(1)`); err != nil {
				t.Fatalf("set the busy bound: %v", err)
			}

			hold, err := openShortBusy(t, path).BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatalf("take the write lock: %v", err)
			}

			defer func() {
				if rollbackErr := hold.Rollback(); rollbackErr != nil {
					t.Logf("rollback: %v", rollbackErr)
				}
			}()

			_, err = conn.ExecContext(t.Context(), `INSERT INTO counts VALUES (1)`)

			got, ok := errors.AsType[*storeerr.Error](err)
			if !ok || !errors.Is(err, namespace.ErrUnavailable) || got.Class() != storeerr.Busy {
				t.Errorf("err = %v, want ErrUnavailable of class busy", err)
			}
		})
	}
}

// endAfter is a context that ends after a number of checks, so that a test can
// end it during a connect and needs no clock. Its channel never closes, because
// the driver checks Err.
type endAfter struct {
	done chan struct{}
	left atomic.Int64
}

// newEndAfter returns a context that ends after n checks.
func newEndAfter(n int64) *endAfter {
	c := &endAfter{done: make(chan struct{}), left: atomic.Int64{}}
	c.left.Store(n)

	return c
}

// Deadline implements context.Context.
func (*endAfter) Deadline() (time.Time, bool) { return time.Time{}, false }

// Done implements context.Context.
func (c *endAfter) Done() <-chan struct{} { return c.done }

// Value implements context.Context.
func (*endAfter) Value(any) any { return nil }

// Err returns nil for each check that is left, and context.Canceled after them.
func (c *endAfter) Err() error {
	if c.left.Add(-1) < 0 {
		return context.Canceled
	}

	return nil
}

// guardedConnectorOf returns the connector of the driver of db for the file at
// path.
func guardedConnectorOf(t *testing.T, db *sql.DB, path string) guardedConnector {
	t.Helper()

	opener, ok := db.Driver().(driver.DriverContext)
	if !ok {
		t.Fatalf("driver %T opens no connector", db.Driver())
	}

	inner, err := opener.OpenConnector("file:" + path + "?_pragma=journal_mode(delete)")
	if err != nil {
		t.Fatalf("open the connector: %v", err)
	}

	return guardedConnector{inner: inner}
}

// connectError connects with ctx and returns the error. A connect with no
// error fails the test.
func connectError(ctx context.Context, t *testing.T, connector driver.Connector) error {
	t.Helper()

	conn, err := connector.Connect(ctx)
	if err == nil {
		t.Fatalf("connect with a context that ends: err = nil (close: %v)", conn.Close())
	}

	return fmt.Errorf("connect: %w", err)
}

// TestAConnectEndsWithTheContextOfItsCaller connects with a context that ended
// before the connect, and with a context that ends during it, while the driver
// opens the file and runs the pragmas of the DSN.
func TestAConnectEndsWithTheContextOfItsCaller(t *testing.T) {
	t.Parallel()

	for _, private := range []bool{false, true} {
		for checks := range int64(4) {
			t.Run(fmt.Sprintf("private %t after %d checks", private, checks), func(t *testing.T) {
				t.Parallel()

				// Each case has its own file, so no other case holds a lock of it.
				db, path := openRestoreConnection(t, stagedConnections()["fence"])

				var connector driver.Connector = guardedConnectorOf(t, db, path)
				if private {
					connector = privateConnector{
						inner: connector, dbPath: path, policy: refuseWide, makeSidecars: true, logger: nil,
					}
				}

				checkInterrupted(t, connectError(newEndAfter(checks), t, connector), context.Canceled)
			})
		}
	}
}

// TestAConnectWaitsForALockUntilTheContextEnds connects to a file that another
// connection has locked. The busy handler checks the context at each try, so
// the end of the context ends the wait, and the error names the lock.
func TestAConnectWaitsForALockUntilTheContextEnds(t *testing.T) {
	t.Parallel()

	db, path := openRestoreConnection(t, stagedConnections()["fence"])
	guarded := guardedConnectorOf(t, db, path)

	hold, err := openShortBusy(t, path).Conn(t.Context())
	if err != nil {
		t.Fatalf("open the connection of the lock: %v", err)
	}

	defer func() {
		if closeErr := hold.Close(); closeErr != nil {
			t.Logf("close: %v", closeErr)
		}
	}()

	if _, err = hold.ExecContext(t.Context(), `BEGIN EXCLUSIVE`); err != nil {
		t.Fatalf("lock the file: %v", err)
	}

	err = connectError(newEndAfter(20), t, guarded)

	got, ok := errors.AsType[*storeerr.Error](err)
	if !ok || !errors.Is(err, namespace.ErrUnavailable) || got.Class() != storeerr.Busy {
		t.Errorf("err = %v, want ErrUnavailable of class busy", err)
	}
}
