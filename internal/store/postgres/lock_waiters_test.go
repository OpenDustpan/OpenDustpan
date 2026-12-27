package postgres_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/postgres"
)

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

	if postgres.BlocksASession(t, tx) {
		t.Fatal("BlocksASession = true before a session waits")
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

	postgres.WaitUntilBlocked(t, tx, done)

	if err = tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit: %v", err)
	}

	if err = <-done; err != nil {
		t.Errorf("the session after the wait = %v, want the lock", err)
	}

	if postgres.BlocksASession(t, conn) {
		t.Error("BlocksASession = true after the end of the transaction")
	}
}
