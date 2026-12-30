package postgres

import (
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/storetest"
)

func TestHeldStackReplayInputs(t *testing.T) {
	t.Parallel()
	s := openChangeOrderStore(t)
	ctx := t.Context()
	storetest.CheckHeldStackReplay(t, func(stmt string, args ...any) {
		coExec(t, s, stmt, args...)
	}, func(in *changehold.Release) (*changehold.StackReplay, error) {
		var out *changehold.StackReplay
		err := s.inTx(ctx, func(q *db.Queries) error {
			var readErr error
			out, readErr = readStackReplay(ctx, q, in)
			return readErr
		})
		return out, err
	})
}
