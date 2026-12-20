package backup_test

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
)

// TestBreakGlassPassesStayOut checks that a backup never copies a break-glass
// pass and that a restore empties the table: a restored pass that a write
// used after the backup would work again.
func TestBreakGlassPassesStayOut(t *testing.T) {
	t.Parallel()

	if !slices.Contains(backup.EmptiedTables, backup.TableGateBreakGlassPasses) {
		t.Errorf("EmptiedTables lacks %q: a restore would bring back a pass", backup.TableGateBreakGlassPasses)
	}

	for name, list := range map[string][]string{
		"Tables": backup.Tables, "AccessTables": backup.AccessTables, "ControlTables": backup.ControlTables,
	} {
		if slices.Contains(list, backup.TableGateBreakGlassPasses) {
			t.Errorf("%s holds %q: a backup or a restore would copy a pass", name, backup.TableGateBreakGlassPasses)
		}
	}

	for _, table := range backup.PortableTables() {
		if table.Table == backup.TableGateBreakGlassPasses {
			t.Errorf("the portable description holds %q: a backup would copy a pass", table.Table)
		}
	}
}
