package backup_test

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
)

// TestFollowsDeliveriesStayEmpty applies until the first writer ships.
func TestFollowsDeliveriesStayEmpty(t *testing.T) {
	t.Parallel()

	if !slices.Contains(backup.EmptiedTables, backup.TableFollowsDeliveries) {
		t.Error("a restore must empty follows_deliveries")
	}
	for _, table := range backup.PortableTables() {
		if table.Table == backup.TableFollowsDeliveries {
			t.Error("a backup must omit follows_deliveries until it has a writer")
		}
	}
}
