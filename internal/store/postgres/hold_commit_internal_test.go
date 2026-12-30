package postgres

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/storetest"
)

func TestAuthorizedHoldCommit(t *testing.T) {
	t.Parallel()
	s := openChangeOrderStore(t)
	storetest.CheckHoldService(t, s, func(stmt string, args ...any) { coExec(t, s, stmt, args...) })
}
