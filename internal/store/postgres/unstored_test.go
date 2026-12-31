package postgres_test

import (
	"os"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestUnstoredStateConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	newHarness := func(t *testing.T) (jobtest.RecorderHarness, func(*testing.T, string) []string) {
		t.Helper()
		r := newRecorderHarness(t, base)

		return r.h, func(t *testing.T, unitID string) []string {
			t.Helper()
			return holdRows(t, r.store, unitID)
		}
	}
	jobtest.RunUnstoredFinishHold(t, newHarness, storetest.WriteHoldState)
	jobtest.RunUnstoredStates(t, func(t *testing.T) (
		jobtest.RecorderHarness,
		func(t *testing.T, statement string),
		func(t *testing.T, session, operation string, token int64, runner string),
	) {
		t.Helper()
		r := newRecorderHarness(t, base)
		pool := postgres.Pool(r.store)
		execSQL := func(t *testing.T, statement string) {
			t.Helper()
			if _, err := pool.Exec(t.Context(), statement); err != nil {
				t.Fatalf("exec %q: %v", statement, err)
			}
		}
		insertSession := func(t *testing.T, session, operation string, token int64, runner string) {
			t.Helper()
			nowMs := time.Now().UnixMilli()
			const q = "INSERT INTO runner_sessions (id, operation_id, token, runner_id, kind, key_public, " +
				"key_created_at_ms, created_at_ms) VALUES ($1, $2, $3, $4, 'launcher', '\\x0102'::bytea, $5, $6)"
			if _, err := pool.Exec(t.Context(), q, session, operation, token, runner, nowMs, nowMs); err != nil {
				t.Fatalf("insert session %s: %v", session, err)
			}
		}

		return r.h, execSQL, insertSession
	})
}
