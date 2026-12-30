package sqlite

import (
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/internal/store/storetest"
)

func TestEndOpenHold(t *testing.T) {
	t.Parallel()
	s := openInternalTemplated(t)
	coExec(t, s, storetest.OpenHoldsForRelease)
	ctx := t.Context()
	storetest.CheckEndOpenHold(t, func(holds ...*changehold.Hold) error {
		return s.inTx(ctx, func(q *db.Queries) error {
			for _, h := range holds {
				if err := endOpenHold(ctx, q, h); err != nil {
					return err
				}
			}
			return nil
		})
	})
	var n int
	if err := s.conn.QueryRowContext(ctx, storetest.CheckReleasedHolds).Scan(&n); err != nil || n != 3 {
		t.Fatalf("rows with expected release evidence = %d, want 3: %v", n, err)
	}
}
