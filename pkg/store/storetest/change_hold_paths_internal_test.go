package storetest

import (
	"testing"

	"opendustpan.org/opendustpan/internal/api/stategate"
)

// TestChangeHoldWritePaths ties the state gate inventory to the cases that
// RunChangeHoldPaths runs on each store. A new path needs a hold decision
// even when its adapter does not check the state.write gate.
func TestChangeHoldWritePaths(t *testing.T) {
	t.Parallel()

	force := []string{"force-unlock without state", "force-unlock without a fence", "force-unlock with a fence"}
	rows := map[stategate.WritePath][]string{
		stategate.PathTFEForceUnlock:   force,
		stategate.PathHTTPForceUnlock:  force,
		stategate.PathTFELock:          {"workspace lock"},
		stategate.PathHTTPLock:         {"workspace lock"},
		stategate.PathTFERollback:      {"workspace lock"},
		stategate.PathTFEUnlockedWrite: {"workspace unlocked declare", "workspace unlocked finalize"},
		stategate.PathHTTPUnlocked:     {"workspace unlocked declare", "workspace unlocked finalize"},
		stategate.PathTFEDelete:        {"workspace delete", "workspace force delete"},
		stategate.PathInventoryRestore: {"workspace undelete", "stack undelete"},
		stategate.PathInventoryPurge:   {"workspace purge", "stack purge"},
		stategate.PathPulumiImport:     {"stack import"},
		stategate.PathPulumiRestore:    {"stack restore"},
		stategate.PathPulumiRename:     {"stack rename"},
		stategate.PathPulumiDelete:     {"stack delete", "stack force delete"},
		stategate.PathPulumiUpdate:     {"stack update", "stack preview"},
	}

	cases := make(map[string]bool)
	paths := append(workspaceHoldPaths(), stackHoldPaths()...)
	for _, p := range append(paths, forceUnlockPaths()...) {
		cases[p.name] = p.goesOn
	}

	for _, path := range append(stategate.CheckedPaths(), stategate.UncheckedPaths()...) {
		// Task 2.2 also covers the cancel of a Pulumi update.
		if path == stategate.PathPulumiCancel {
			continue
		}

		if len(rows[path]) == 0 {
			t.Errorf("%s has no change hold test", path)
		}

		for _, name := range rows[path] {
			want := path == stategate.PathInventoryPurge || name == "stack preview"
			if allowed, found := cases[name]; !found || allowed != want {
				t.Errorf("%s needs the store case %q with allowed = %t", path, name, want)
			}
		}

		delete(rows, path)
	}

	for path := range rows {
		t.Errorf("%s is no longer in the state gate inventory", path)
	}
}
