package sqlite

import (
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/internal/store/storetest"
)

func TestPrepareStackRelease(t *testing.T) {
	t.Parallel()
	s := openInternalTemplated(t)
	ctx := t.Context()
	storetest.CheckStackRelease(t, storetest.StackReleaseFixture{
		Seed: func(stmt string, args ...any) { coExec(t, s, stmt, args...) },
		SecondWriter: func(stmt string) bool {
			_, err := s.conn.ExecContext(ctx, stmt)
			return isUniqueViolation(err)
		},
		Preflight: func(in *changehold.Release) (*changehold.StackRelease, error) {
			var out *changehold.StackRelease
			err := s.inTx(ctx, func(q *db.Queries) error {
				var err error
				out, err = prepareStackRelease(ctx, q, in)
				return err
			})
			return out, err
		},
	})
}
