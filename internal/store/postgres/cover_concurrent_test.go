package postgres_test

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// lockServerAuditScopeSQL takes the advisory lock that every writer of a reach
// input takes (the query LockServerAuditScope). If the key of the query changes
// and this one does not, no writer waits and the lock-wait case fails.
const lockServerAuditScopeSQL = "SELECT pg_advisory_xact_lock(" +
	"hashtextextended(current_schema() || ':server audit scope', 0))"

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

	if _, err = tx.Exec(t.Context(), lockServerAuditScopeSQL); err != nil {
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

// otherSchemaLimit is the time that an append in one schema has while a
// transaction holds the lock of the scope @server in another schema.
const otherSchemaLimit = 20 * time.Second

// TestServerAuditLockIsPerSchema proves that two installations in two schemas
// of one database do not wait for each other. A transaction holds the lock of
// the scope @server in the first schema. An append in the second schema then
// ends, and an append in the first one waits for the release.
func TestServerAuditLockIsPerSchema(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL concurrency suite", envURL)
	}

	// An advisory lock is local to one database, so the two schemas must be in
	// the same one. isolatedURL gives each store a database of its own.
	firstURL := emptySchemaURL(t, base)
	first := &lockHoldingStore{Store: openURL(t, firstURL), url: firstURL}
	second := openURL(t, emptySchemaURL(t, base))

	entry := new(audit.Entry)
	entry.At = time.Date(2026, time.December, 22, 12, 0, 0, 0, time.UTC)
	entry.Namespace = audit.ServerScope
	entry.Subject = "server"
	entry.Action = "server:append"
	entry.Object = "server"
	entry.Channel = audit.ChannelAPI
	entry.Kind = audit.KindChange
	entry.Outcome = audit.OutcomeSuccess

	release := first.HoldServerLock(t)
	waiting := make(chan error, 1)

	go func() {
		_, err := first.AppendServer(t.Context(), *entry)
		waiting <- err
	}()

	ctx, cancel := context.WithTimeout(t.Context(), otherSchemaLimit)
	defer cancel()

	if _, err := second.AppendServer(ctx, *entry); err != nil {
		t.Errorf("append while another schema holds its lock: %v", err)
	}

	select {
	case err := <-waiting:
		t.Errorf("the append in the locked schema did not wait: %v", err)
	default:
	}

	release()

	if err := <-waiting; err != nil {
		t.Errorf("append after the release: %v", err)
	}
}
