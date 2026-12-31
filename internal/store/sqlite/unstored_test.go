package sqlite_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestUnstoredStateConformance(t *testing.T) {
	t.Parallel()

	newHarness := func(t *testing.T) (jobtest.RecorderHarness, func(*testing.T, string) []string) {
		t.Helper()
		r := newRecorderHarness(t)

		return r.h, func(t *testing.T, unitID string) []string {
			t.Helper()
			return holdRows(t, r.store, unitID)
		}
	}
	jobtest.RunUnstoredFinishHold(t, newHarness, storetest.WriteHoldState)
	jobtest.RunUnstoredStates(t, func(t *testing.T) jobtest.UnstoredWorld {
		t.Helper()
		r := newRecorderHarness(t)
		raw := sqlite.DB(r.store)

		return jobtest.UnstoredWorld{
			RecorderHarness: r.h,
			Exec: func(t *testing.T, statement string) {
				t.Helper()
				if _, err := raw.ExecContext(t.Context(), statement); err != nil {
					t.Fatalf("exec %q: %v", statement, err)
				}
			},
			InsertSession: func(t *testing.T, session, operation string, token int64, runner string) {
				t.Helper()
				nowMs := time.Now().UnixMilli()
				const q = "INSERT INTO runner_sessions (id, operation_id, token, runner_id, kind, key_public, " +
					"key_created_at_ms, created_at_ms) VALUES (?, ?, ?, ?, 'launcher', x'0102', ?, ?)"
				_, execErr := raw.ExecContext(
					t.Context(),
					q,
					session,
					operation,
					token,
					runner,
					nowMs,
					nowMs,
				)
				if execErr != nil {
					t.Fatalf("insert session %s: %v", session, execErr)
				}
			},
		}
	})
}
