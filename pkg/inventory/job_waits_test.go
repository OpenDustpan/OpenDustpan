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

	entry = entry.WithJobWaits(queued, approval).WithRunningSince(queued)
	checkDerivedStates(t, entry, []inventory.StateSince{
		{State: inventory.StateAwaitingApproval, Since: approval},
		{State: inventory.StateRunning, Since: queued},
		{State: inventory.StateQueued, Since: queued},
	})
	cleared := entry.WithJobWaits(time.Time{}, time.Time{}).WithRunningSince(time.Time{})
	checkDerivedStates(t, cleared, []inventory.StateSince{})
}
