package postgres_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/pkg/runner"
)

// TestNonceDeletedDuringUseStaysRefused holds the delete of an expired nonce
// open while a second use of the nonce waits for it. The nonce expires during
// the wait. The use reads the clock after its insert, so it refuses the proof.
// With a read before the insert, the nonce comes back.
func TestNonceDeletedDuringUseStaysRefused(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	schemaURL := isolatedURL(t, base)
	r := openURL(t, schemaURL).Runners()

	conn, err := pgx.Connect(t.Context(), schemaURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(context.Background()); closeErr != nil {
			t.Errorf("close: %v", closeErr)
		}
	})

	var dbNow time.Time
	if err = conn.QueryRow(t.Context(), `SELECT clock_timestamp()`).Scan(&dbNow); err != nil {
		t.Fatalf("read the clock: %v", err)
	}

	const subject, nonce = "rn-1", "0123456789abcdef0123456789abcdef"

	expires := dbNow.Add(10 * time.Second)
	if err = r.UseNonce(t.Context(), subject, nonce, expires); err != nil {
		t.Fatalf("UseNonce: %v", err)
	}

	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	if _, err = tx.Exec(t.Context(), `DELETE FROM runner_nonces WHERE nonce = $1`, nonce); err != nil {
		t.Fatalf("delete the nonce: %v", err)
	}

	ctx, done := t.Context(), make(chan error, 1)
	go func() { done <- r.UseNonce(ctx, subject, nonce, expires) }()

	// The second use waits before the expiry, and the delete commits after it.
	waitForNonce(t, tx, done, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
WHERE wait_event_type = 'Lock' AND pg_backend_pid() = ANY (pg_blocking_pids(pid)))`)
	waitForNonce(t, tx, done, `SELECT clock_timestamp() > $1::timestamptz + interval '10 milliseconds'`, expires)

	if err = tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the delete: %v", err)
	}

	if err = <-done; !errors.Is(err, runner.ErrProofStale) {
		t.Fatalf("UseNonce of a nonce that another transaction deleted = %v, want ErrProofStale", err)
	}
}

// waitForNonce asks the database through tx until ask is true. Each round trip
// is the pause between two asks. The test timeout ends a wait that never comes.
func waitForNonce(t *testing.T, tx pgx.Tx, done <-chan error, ask string, args ...any) {
	t.Helper()

	for ok := false; !ok; {
		select {
		case err := <-done:
			t.Fatalf("UseNonce returned %v while another transaction held the delete", err)
		default:
		}

		// The activity view is cached for the life of a transaction.
		if _, err := tx.Exec(t.Context(), `SELECT pg_stat_clear_snapshot()`); err != nil {
			t.Fatalf("clear the activity snapshot: %v", err)
		}

		if err := tx.QueryRow(t.Context(), ask, args...).Scan(&ok); err != nil {
			t.Fatalf("ask %q: %v", ask, err)
		}
	}
}
