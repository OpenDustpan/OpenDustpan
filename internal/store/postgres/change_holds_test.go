package postgres_test

import (
	"os"
	"testing"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
)

func TestChangeHoldConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	jobtest.RunChangeHolds(t, func(t *testing.T) jobtest.ChangeHolds {
		t.Helper()

		r := newRecorderHarness(t, base)

		return jobtest.ChangeHolds{
			RecorderHarness: r.h,
			Holds: func(t *testing.T, unitID string) []jobtest.HoldRow {
				t.Helper()

				return holdRows(t, r.store, unitID)
			},
		}
	})
}

// holdRows reads the change holds of the unit unitID.
func holdRows(t *testing.T, s *postgres.Store, unitID string) []jobtest.HoldRow {
	t.Helper()

	const text = `SELECT phase, open_code, end_kind FROM change_holds WHERE unit_id = $1 ORDER BY phase`

	rows, err := postgres.Pool(s).Query(t.Context(), text, unitID)
	if err != nil {
		t.Fatalf("read the change holds: %v", err)
	}

	defer rows.Close()

	var out []jobtest.HoldRow

	for rows.Next() {
		var r jobtest.HoldRow
		if err := rows.Scan(&r.Phase, &r.OpenCode, &r.EndKind); err != nil {
			t.Fatalf("scan a change hold: %v", err)
		}

		out = append(out, r)
	}

	if err := rows.Err(); err != nil {
		t.Fatalf("read the change holds: %v", err)
	}

	return out
}
