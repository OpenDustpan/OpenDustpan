package postgres

import (
	"testing"
	"time"
)

// BlocksASession reports whether a session waits for a lock of holder now. The
// holder is a connection, or its open transaction.
//
// It reads pg_locks and not pg_stat_activity. PostgreSQL keeps the sessions of
// pg_stat_activity from the first read until the transaction ends, so an open
// transaction never sees a session that starts later. Each read of pg_locks
// shows the locks of that moment.
func BlocksASession(t *testing.T, holder rowRunner) bool {
	t.Helper()

	const ask = `SELECT EXISTS (
		SELECT 1 FROM pg_locks WHERE NOT granted AND pg_backend_pid() = ANY (pg_blocking_pids(pid)))`

	var blocks bool
	if err := holder.QueryRow(t.Context(), ask).Scan(&blocks); err != nil {
		t.Fatalf("read the lock waiters: %v", err)
	}

	return blocks
}

// WaitUntilBlocked returns when a session waits for a lock of holder. It fails
// the test when the call that must wait sends its answer on done first. The
// statement timeout of the store ends a call that waits for another lock.
func WaitUntilBlocked[A any](t *testing.T, holder rowRunner, done <-chan A) {
	t.Helper()

	const poll = 5 * time.Millisecond

	tick := time.NewTicker(poll)
	defer tick.Stop()

	for !BlocksASession(t, holder) {
		select {
		case early := <-done:
			t.Fatalf("the call did not wait for the lock: %+v", early)
		case <-tick.C:
		}
	}
}
