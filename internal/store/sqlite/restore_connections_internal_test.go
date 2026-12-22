package sqlite

import (
	"context"
	"database/sql"
	"errors"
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
