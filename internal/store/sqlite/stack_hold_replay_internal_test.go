package sqlite

import (
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/internal/store/storetest"
)

func TestHeldStackReplayInputs(t *testing.T) {
	t.Parallel()
	s := openInternalTemplated(t)
	storetest.CheckHeldStackReplay(t, func(stmt string, args ...any) {
		stmt = strings.ReplaceAll(stmt, "features", "features_json")
		coExec(t, s, stmt, args...)
	}, readHeldInputs(t, s))
}

func readHeldInputs(t *testing.T, s *Store) func(in *changehold.Release) (*changehold.StackReplay, error) {
	t.Helper()
	return func(in *changehold.Release) (*changehold.StackReplay, error) {
		ctx := t.Context()
		var out *changehold.StackReplay
		err := s.inTx(ctx, func(q *db.Queries) error {
			var readErr error
			out, readErr = readStackReplay(ctx, q, in)
			return readErr
		})
		return out, err
	}
}

func TestPublishHeldStack(t *testing.T) {
	t.Parallel()
	s := openInternalTemplated(t)
	storetest.CheckPublishHeldStack(t, s, stackHoldFixture(t, s), readHeldInputs(t, s), s.publishHeldStack)
}
