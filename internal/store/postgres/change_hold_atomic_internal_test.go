package postgres

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestUnlockedHoldCommit(t *testing.T) {
	t.Parallel()
	s := openChangeOrderStore(t)
	exec := func(statement string) { coExec(t, s, statement) }
	fault := func(on bool) {
		if on {
			armHousekeepingAuditFault(t, s)
		} else {
			disarmHousekeepingAuditFault(t, s)
		}
	}
	storetest.CheckHoldCommit(t, s, exec, fault, func(c *storetest.HoldCommit) error {
		return s.releaseUnlockedHolds(t.Context(), &c.Release, &unlockedHoldFence{
			revision: c.Revision, current: c.Parent, version: c.Version,
		})
	})
}
