package storetest

import (
	"testing"

	"opendustpan.org/opendustpan/internal/unmanaged"
	"opendustpan.org/opendustpan/pkg/runner"
)

// sweepTargeter is a RestoreStore capability of the store tests: it gives the
// store of the targets of the search for unmanaged resources to use.
type sweepTargeter interface {
	UseSweepTargets(use func(unmanaged.ScanStore))
}

// testRestoreTurnsSweepTargetsOn records a known gap, with the rule "open" in
// endedrecords.All: a target that a person disabled or deleted after the backup
// is on again after the restore. The change that closes the gap turns this case
// round.
func testRestoreTurnsSweepTargetsOn(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		s := newStore(t)

		targeter, ok := s.(sweepTargeter)
		if !ok {
			skipPartialStore(t, s)
			t.Fatal("the store keeps no sweep targets")
		}

		var targets unmanaged.ScanStore

		targeter.UseSweepTargets(func(store unmanaged.ScanStore) { targets = store })

		c := newRunnerCase(t, s)
		fence, entry := c.ns.Fence(), lifecycleEntry(c.ns.Name, "namespace:manage-runners")
		c.addPoolFor(t, "sweeps", runner.PurposeSweeps)

		target := func(name string, enabled bool) unmanaged.Target {
			return unmanaged.Target{
				ID: "", Namespace: c.ns.Name, Name: name, Pool: "sweeps",
				Scopes: []unmanaged.TargetScope{
					{Provider: unmanaged.ProviderAWS, Scope: "123456789012", Regions: nil},
				},
				Command: []string{"inventory-sweep"}, Every: 0, Timeout: 0, Enabled: enabled,
			}
		}

		for _, name := range []string{"deleted", "disabled"} {
			mustDo(t, "create the target "+name, targets.CreateTarget(t.Context(), target(name, true), fence, entry))
		}

		restoreKind(t, swapStores{src: s, dst: s}, kind, func() {
			mustDo(t, "disable a target", targets.UpdateTarget(t.Context(), target("disabled", false), fence, entry))
			mustDo(t, "delete a target", targets.DeleteTarget(t.Context(), c.ns.Name, "deleted", fence, entry))

			changed, err := targets.Targets(t.Context(), c.ns.Name)
			mustDo(t, "read the changed targets", err)

			if len(changed) != 1 || changed[0].Name != "disabled" || changed[0].Enabled {
				t.Fatalf("targets before the restore = %+v, want one that is off", changed)
			}
		})

		got, err := targets.Targets(t.Context(), c.ns.Name)
		mustDo(t, "read the targets", err)

		if len(got) != 2 || !got[0].Enabled || !got[1].Enabled {
			t.Errorf("targets after the restore = %+v, want both on: when the gap is closed, turn this case round", got)
		}
	})
}
