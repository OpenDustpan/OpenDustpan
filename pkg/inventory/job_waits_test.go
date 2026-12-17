package inventory_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/inventory"
)

func TestStoredUnitStates(t *testing.T) {
	t.Parallel()

	queued := time.Unix(0, 0).UTC()
	approval := queued.Add(time.Minute)

	var entry inventory.Entry

	entry = entry.WithJobWaits(queued, approval)
	checkDerivedStates(t, entry, []inventory.StateSince{
		{State: inventory.StateAwaitingApproval, Since: approval},
		{State: inventory.StateQueued, Since: queued},
	})
	checkDerivedStates(t, entry.WithJobWaits(time.Time{}, time.Time{}), []inventory.StateSince{})
}
