package postgres_test

import (
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestUpdateJobClaimConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	storetest.RunUpdateJobClaim(t, func(t *testing.T) storetest.UpdateJobClaimWorld {
		t.Helper()

		s, raw := openJobTokenStore(t, base)

		return storetest.UpdateJobClaimWorld{
			Updates: s, Jobs: s.Jobs(), Durable: s.DurableOperationsPort(),
			Exec: func(t *testing.T, statement string) {
				t.Helper()

				if _, err := raw.Exec(t.Context(), statement); err != nil {
					t.Fatalf("exec %q: %v", statement, err)
				}
			},
			Race: func(t *testing.T, statement string, write func() error) error {
				t.Helper()

				return raceUpdateWrite(t, raw, statement, write)
			},
		}
	})
}

// raceUpdateWrite runs statement in an open transaction of raw, starts write,
// waits until it waits for a lock, commits, and returns the error of write.
func raceUpdateWrite(t *testing.T, raw *pgx.Conn, statement string, write func() error) error {
	t.Helper()

	tx, err := raw.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	if _, err := tx.Exec(t.Context(), statement); err != nil {
		t.Fatalf("exec %q: %v", statement, err)
	}

	done := make(chan error, 1)

	go func() { done <- write() }()

	blocked := func() bool {
		var waiting int

		const ask = `SELECT count(*) FROM pg_stat_activity WHERE pg_backend_pid() = ANY(pg_blocking_pids(pid))`

		if _, err := tx.Exec(t.Context(), `SELECT pg_stat_clear_snapshot()`); err != nil {
			t.Fatalf("clear the activity snapshot: %v", err)
		}

		if err := tx.QueryRow(t.Context(), ask).Scan(&waiting); err != nil {
			t.Fatalf("ask for the lock waiters: %v", err)
		}

		return waiting > 0
	}

	// Each round trip is the pause between two asks. A write that does not
	// wait ends the loop with its answer.
	for !blocked() {
		select {
		case err := <-done:
			t.Errorf("the write did not wait for the open change: it returned %v", err)

			return err
		default:
		}
	}

	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit: %v", err)
	}

	return <-done
}
