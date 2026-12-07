package sqlite_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// lockHoldingStore is a store with the capability to hold the write lock of
// its database file on a second handle.
type lockHoldingStore struct {
	*sqlite.Store

	path string
}

var _ storetest.ServerLockHolder = (*lockHoldingStore)(nil)

// HoldServerLock implements storetest.ServerLockHolder. SQLite has no lock for
// the scope @server: each write transaction takes the write lock of the
// database, so the lock of a second handle with an open write transaction
// stops every writer of the store.
func (s *lockHoldingStore) HoldServerLock(t *testing.T) func() {
	t.Helper()

	raw, err := openRawDB(s.path)
	if err != nil {
		t.Fatalf("open the second handle: %v", err)
	}

	conn, err := raw.Conn(t.Context())
	if err != nil {
		t.Fatalf("take the second connection: %v", err)
	}

	if _, err = conn.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("hold the write lock: %v", err)
	}

	var once sync.Once

	release := func() {
		once.Do(func() { releaseRawLock(t, raw, conn) })
	}

	t.Cleanup(release)

	return release
}

// releaseRawLock ends the write transaction of conn and closes the handle.
func releaseRawLock(t *testing.T, raw *sql.DB, conn *sql.Conn) {
	t.Helper()

	// The context of the test ends before its cleanup functions run, so the
	// release must not depend on it.
	if _, err := conn.ExecContext(context.WithoutCancel(t.Context()), "ROLLBACK"); err != nil {
		t.Errorf("release the write lock: %v", err)
	}

	if err := conn.Close(); err != nil {
		t.Errorf("close the second connection: %v", err)
	}

	if err := raw.Close(); err != nil {
		t.Errorf("close the second handle: %v", err)
	}
}

// TestCoverConcurrent runs the cases of the cover check in the write
// transaction of a grant or a member add, and the cases of the writers of a
// reach input.
func TestCoverConcurrent(t *testing.T) {
	t.Parallel()

	storetest.RunCoverConcurrent(t, func(t *testing.T) storetest.CoverConcurrentStore {
		t.Helper()

		path := filepath.Join(t.TempDir(), "dustpan.db")

		copyTemplate(t, path)

		return &lockHoldingStore{Store: openPath(t, path), path: path}
	})
}
