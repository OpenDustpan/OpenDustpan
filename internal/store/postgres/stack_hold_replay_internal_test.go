package postgres

import (
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/storetest"
)

func TestHeldStackReplayInputs(t *testing.T) {
	t.Parallel()
	s := openChangeOrderStore(t)
	storetest.CheckHeldStackReplay(t, func(stmt string, args ...any) {
		coExec(t, s, stmt, args...)
	}, readHeldInputs(t, s))
}

func readHeldInputs(t *testing.T, s *Store) func(in *changehold.Release) (*changehold.StackReplay, error) {
	t.Helper()
	return func(in *changehold.Release) (*changehold.StackReplay, error) {
		ctx := t.Context()
		var out *changehold.StackReplay
		err := s.inSharedAppendTx(ctx, in.Fence, func(held auditlock.Tx) error {
			var readErr error
			out, readErr = readStackReplay(ctx, held, in)
			return readErr
		})
		return out, err
	}
}

func TestPublishHeldStack(t *testing.T) {
	t.Parallel()
	s := openChangeOrderStore(t)
	storetest.CheckPublishHeldStack(t, s, stackHoldFixture(t, s), readHeldInputs(t, s), s.publishHeldStack)
}
