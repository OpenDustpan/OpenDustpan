package postgres_test

import (
	"context"
	"os"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// serverAuditScopeLockKey is the key of the advisory lock that every writer of
// a reach input takes (the query LockServerAuditScope). If the key changes and
// this value does not, no writer waits and the lock-wait case fails.
const serverAuditScopeLockKey = 418581342580

// lockHoldingStore is a store with the capability to hold the advisory lock of
// the scope @server on a second connection.
type lockHoldingStore struct {
	*postgres.Store

	url string
}

var _ storetest.ServerLockHolder = (*lockHoldingStore)(nil)

// HoldServerLock implements storetest.ServerLockHolder: it opens a second
// connection, starts a transaction and takes the transaction-level advisory
// lock of the scope @server. The lock ends with the transaction.
func (s *lockHoldingStore) HoldServerLock(t *testing.T) func() {
	t.Helper()

	conn, err := pgx.Connect(t.Context(), s.url)
	if err != nil {
		t.Fatalf("connect the second connection: %v", err)
	}

	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the lock transaction: %v", err)
	}

	if _, err = tx.Exec(t.Context(), "SELECT pg_advisory_xact_lock($1)", serverAuditScopeLockKey); err != nil {
		t.Fatalf("take the lock of the scope @server: %v", err)
	}

	var once sync.Once

	release := func() {
		once.Do(func() {
			// The context of the test ends before its cleanup functions run,
			// so the release must not depend on it.
			ctx := context.WithoutCancel(t.Context())

			if rbErr := tx.Rollback(ctx); rbErr != nil {
				t.Errorf("release the lock of the scope @server: %v", rbErr)
			}

			if closeErr := conn.Close(ctx); closeErr != nil {
				t.Errorf("close the second connection: %v", closeErr)
			}
		})
	}

	t.Cleanup(release)

	return release
}

// TestCoverConcurrent runs the cases of the cover check in the write
// transaction of a grant or a member add, and the cases of the writers of a
// reach input.
func TestCoverConcurrent(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL concurrency suite", envURL)
	}

	storetest.RunCoverConcurrent(t, func(t *testing.T) storetest.CoverConcurrentStore {
		t.Helper()

		schemaURL := isolatedURL(t, base)

		return &lockHoldingStore{Store: openURL(t, schemaURL), url: schemaURL}
	})
}
