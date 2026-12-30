package sqlite

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/storetest"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
)

func TestAuthorizedHoldCommit(t *testing.T) {
	t.Parallel()
	s := openInternalTemplated(t)
	storetest.CheckHoldService(t, s, func(stmt string, args ...any) { coExec(t, s, stmt, args...) })
}

func TestKeyedWorkspaceRelease(t *testing.T) {
	t.Parallel()
	s := openInternalTemplated(t)
	gateUnitFixture(t, s)
	keys := s.Idempotency(idempotencytest.TestWrapper(t, 1))
	storetest.CheckKeyedWorkspaceRelease(t, s, keys, func(stmt string) { coExec(t, s, stmt) })
}

func TestKeyedDeletedStackRelease(t *testing.T) {
	t.Parallel()
	s := openInternalTemplated(t)
	storetest.CheckKeyedDeletedStack(t, stackHoldFixture(t, s), s.CommitDeletedStackForTest)
}
