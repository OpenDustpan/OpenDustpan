package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
			return openFencedStaged(path)
		},
		"first pass": func(_ context.Context, path string) (*sql.DB, error) {
			return openStagedFirstPass(path)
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

// connectBound is far above the deadline of a connect in the tests and far
// below the busy timeout of ten seconds of the connections.
const connectBound = 5 * time.Second

// TestADeadlineEndsTheConnectOfAStagedConnection holds the exclusive lock of a
// staged file. The journal mode pragma of the connect waits for it. The
// connection of the access tables sets no journal mode, so its first read
// waits. The deadline of the caller ends each wait, not the busy timeout: a
// restore connects while it holds the write lock of the store.
// Real time: it proves that a real deadline ends a wait of SQLite.
func TestADeadlineEndsTheConnectOfAStagedConnection(t *testing.T) {
	t.Parallel()

	for name, open := range stagedConnections() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			seed, path := openRestoreConnection(t, open)
			if err := seed.Close(); err != nil {
				t.Fatalf("close the first connection: %v", err)
			}

			holdExclusive(t, path)

			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()

			start := time.Now()

			// The wait ends as a busy file. A machine that is slow enough ends
			// the context before the wait starts.
			err := connectOnce(ctx, t, open, path)
			if !errors.Is(err, namespace.ErrUnavailable) && !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("connect to a locked file: err = %v, want ErrUnavailable", err)
			}

			if took := time.Since(start); took > connectBound {
				t.Errorf("the connect took %s after a deadline of 200ms, want less than %s", took, connectBound)
			}
		})
	}
}

// holdExclusive takes the exclusive lock of the database at path until the
// test ends.
func holdExclusive(t *testing.T, path string) {
	t.Helper()

	db, err := openGuarded("file:" + path + "?_txlock=exclusive&_pragma=journal_mode(delete)")
	if err != nil {
		t.Fatalf("open the holder: %v", err)
	}

	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatalf("take the exclusive lock: %v", err)
	}

	t.Cleanup(func() {
		if err := errors.Join(tx.Rollback(), db.Close()); err != nil && !errors.Is(err, sql.ErrTxDone) {
			t.Logf("close the holder: %v", err)
		}
	})
}

// connectOnce opens the file at path with open and reads it one time, because
// some openers connect at the first use only.
func connectOnce(ctx context.Context, t *testing.T, open openRestoreFile, path string) error {
	t.Helper()

	conn, err := open(ctx, path)
	if err != nil {
		return err
	}

	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Logf("close: %v", closeErr)
		}
	}()

	var n int64

	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM counts`).Scan(&n); err != nil {
		return fmt.Errorf("read the table: %w", err)
	}

	return nil
}

// TestOpenPrivateRefusesAnEmptyPath proves that no caller can open a file with
// no file mode layer by a missing path.
func TestOpenPrivateRefusesAnEmptyPath(t *testing.T) {
	t.Parallel()

	conn, err := openPrivate("file:"+filepath.Join(t.TempDir(), "file.db"), "")
	if !errors.Is(err, errNoPrivatePath) || conn != nil {
		t.Fatalf("open with no path = %v, %v; want errNoPrivatePath", conn, err)
	}
}
