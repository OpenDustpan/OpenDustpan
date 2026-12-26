package sqlite_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
)

func TestChangeHoldConformance(t *testing.T) {
	t.Parallel()

	jobtest.RunChangeHolds(t, func(t *testing.T) jobtest.ChangeHolds {
		t.Helper()

		r := newRecorderHarness(t)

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
func holdRows(t *testing.T, s *sqlite.Store, unitID string) []jobtest.HoldRow {
	t.Helper()

	const text = `SELECT phase, open_code, end_kind FROM change_holds WHERE unit_id = ? ORDER BY phase`

	rows, err := sqlite.DB(s).QueryContext(t.Context(), text, unitID)
	if err != nil {
		t.Fatalf("read the change holds: %v", err)
	}

	defer func() {
		if err := rows.Close(); err != nil {
			t.Errorf("close the rows: %v", err)
		}
	}()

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
