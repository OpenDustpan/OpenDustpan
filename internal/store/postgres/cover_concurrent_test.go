package postgres_test

import (
	"context"
	"errors"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// lockServerAuditScopeSQL takes the advisory lock that every writer of a reach
// input takes (the query LockServerAuditScope). If the key of the query changes
// and this one does not, no writer waits and the lock-wait case fails.
const lockServerAuditScopeSQL = "SELECT pg_advisory_xact_lock(" +
	"hashtextextended(NULLIF(current_setting('search_path'), '') || ':server audit scope', 0))"

// storePath returns the search path that a store sets on its connections for
// the schema that rawURL names.
func storePath(t *testing.T, rawURL string) string {
	t.Helper()

	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse the schema URL: %v", err)
	}

	live := u.Query().Get("search_path")

	return pgx.Identifier{live}.Sanitize() + ", " + pgx.Identifier{live + "_control"}.Sanitize()
}

// useStorePath gives conn the search path that a store sets on its
// connections for the schema that rawURL names, so conn takes the same lock.
func useStorePath(t *testing.T, conn *pgx.Conn, rawURL string) {
	t.Helper()

	path := storePath(t, rawURL)

	if _, err := conn.Exec(t.Context(), "SELECT set_config('search_path', $1, false)", path); err != nil {
		t.Fatalf("set the search path: %v", err)
	}
}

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

	useStorePath(t, conn, s.url)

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

	waitForAdvisoryWaiter(ctx, t, firstURL, waiting)
	release()

	if err := <-waiting; err != nil {
		t.Errorf("append after the release: %v", err)
	}
}

// waitForAdvisoryWaiter waits until a session with the schema of schemaURL
// waits for an advisory lock. It fails when the append ends without a wait, or
// when ctx ends.
func waitForAdvisoryWaiter(ctx context.Context, t *testing.T, schemaURL string, ended <-chan error) {
	t.Helper()

	conn, err := pgx.Connect(ctx, schemaURL)
	if err != nil {
		t.Fatalf("connect to read the locks: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(context.WithoutCancel(ctx)); closeErr != nil {
			t.Errorf("close the connection that reads the locks: %v", closeErr)
		}
	}()

	const query = `SELECT EXISTS (
		SELECT 1 FROM pg_locks l
		WHERE l.locktype = 'advisory' AND NOT l.granted
			AND l.database = (SELECT oid FROM pg_database WHERE datname = current_database())
			AND (l.classid::bigint << 32 | l.objid::bigint) = hashtextextended($1::text || ':server audit scope', 0)
	)`

	path := storePath(t, schemaURL)

	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()

	for {
		var found bool

		if err = conn.QueryRow(ctx, query, path).Scan(&found); err != nil {
			t.Fatalf("the append in the locked schema did not wait: %v", err)
		}

		if found {
			return
		}

		select {
		case endErr := <-ended:
			t.Fatalf("the append in the locked schema ended with no wait: %v", endErr)
		case <-poll.C:
		}
	}
}

// TestFailedBackupWaitsBeforeTheSwapLock holds the audit lock while
// FinishBackup waits for it. A restore must still be able to take the
// exclusive lock of the revocation journal at this point.
func TestFailedBackupWaitsBeforeTheSwapLock(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL concurrency suite", envURL)
	}
	raw := isolatedURL(t, base)
	s := &lockHoldingStore{Store: openURL(t, raw), url: raw}
	ctx, cancel := context.WithTimeout(t.Context(), otherSchemaLimit)
	defer cancel()
	conn, err := pgx.Connect(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := conn.Close(context.WithoutCancel(ctx)); closeErr != nil {
			t.Errorf("close: %v", closeErr)
		}
	}()
	useStorePath(t, conn, raw)
	release := s.HoldServerLock(t)
	waiting := make(chan error, 1)
	go func() {
		fence := durable.StepFence{Operation: "op-missing", Token: 1, Step: durable.StepFailed}
		end := backup.End{EndedAt: time.UnixMilli(1), Failure: backup.StoppedFailure(), Attempt: ""}
		_, finishErr := s.FinishBackup(ctx, fence, "bkp-missing", end)
		waiting <- finishErr
	}()
	waitForAdvisoryWaiter(ctx, t, raw, waiting)
	const lock = `BEGIN; LOCK TABLE maintenance_revocations IN ACCESS EXCLUSIVE MODE NOWAIT; ROLLBACK`
	if _, err := conn.Exec(ctx, lock); err != nil {
		t.Errorf("the failed backup blocked the swap while waiting for the audit lock: %v", err)
	}
	release()
	if err := <-waiting; !errors.Is(err, durable.ErrClaimLost) {
		t.Errorf("finish = %v, want the missing claim refusal", err)
	}
}
