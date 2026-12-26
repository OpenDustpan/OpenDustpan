package postgres_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// lockHolder is the session that holds a lock: a connection, or its open
// transaction.
type lockHolder interface {
	QueryRow(ctx context.Context, query string, args ...any) pgx.Row
}

// blocksASession reports whether a session waits for a lock of holder now.
//
// It reads pg_locks and not pg_stat_activity. PostgreSQL keeps the sessions of
// pg_stat_activity from the first read until the transaction ends, so an open
// transaction never sees a session that starts later. Each read of pg_locks
// shows the locks of that moment.
func blocksASession(t *testing.T, holder lockHolder) bool {
	t.Helper()

	const ask = `SELECT EXISTS (
		SELECT 1 FROM pg_locks WHERE NOT granted AND pg_backend_pid() = ANY (pg_blocking_pids(pid)))`

	var blocks bool
	if err := holder.QueryRow(t.Context(), ask).Scan(&blocks); err != nil {
		t.Fatalf("read the lock waiters: %v", err)
	}

	return blocks
}

// waitUntilBlocked returns when a session waits for a lock of holder. It fails
// the test when the call that must wait sends its answer on done first. The
// statement timeout of the store ends a call that waits for another lock.
func waitUntilBlocked[A any](t *testing.T, holder lockHolder, done <-chan A) {
	t.Helper()

	const poll = 5 * time.Millisecond

	tick := time.NewTicker(poll)
	defer tick.Stop()

	for !blocksASession(t, holder) {
		select {
		case early := <-done:
			t.Fatalf("the call did not wait for the lock: %+v", early)
		case <-tick.C:
		}
	}
}

// TestBlocksASessionThatStartsAfterTheFirstRead reads the waiters in the
// transaction that holds the lock, then starts the session that waits. The next
// reads in the same transaction must find it.
func TestBlocksASessionThatStartsAfterTheFirstRead(t *testing.T) {
	t.Parallel()

	schemaURL := isolatedURL(t, sourceFilterBase(t))
	conn := rawSettingConn(t, schemaURL)

	t.Cleanup(func() { closeSettingConn(t, conn) })

	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	const lock = `SELECT pg_advisory_xact_lock(hashtext(current_schema()))`
	if _, err = tx.Exec(t.Context(), lock); err != nil {
		t.Fatalf("take the lock: %v", err)
	}

	if blocksASession(t, tx) {
		t.Fatal("blocksASession = true before a session waits")
	}

	later := rawSettingConn(t, schemaURL)

	t.Cleanup(func() { closeSettingConn(t, later) })

	// The limit ends the wait when the reads do not find the session.
	if _, err = later.Exec(t.Context(), `SET lock_timeout = '10s'`); err != nil {
		t.Fatalf("limit the wait: %v", err)
	}

	done := make(chan error, 1)

	go func() {
		_, lockErr := later.Exec(t.Context(), lock)
		done <- lockErr
	}()

	waitUntilBlocked(t, tx, done)

	if err = tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit: %v", err)
	}

	if err = <-done; err != nil {
		t.Errorf("the session after the wait = %v, want the lock", err)
	}

	if blocksASession(t, conn) {
		t.Error("blocksASession = true after the end of the transaction")
	}
}
