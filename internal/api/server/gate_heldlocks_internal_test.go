package server

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/inventory"
)

// TestInScopeMatchesEachLevel checks which locked unit each level of scope
// holds: a unit of another namespace, of another collection or with another
// ID is out of the scope, and a blueprint or a profile holds no unit at
// state.write.
func TestInScopeMatchesEachLevel(t *testing.T) {
	t.Parallel()

	mustScope := func(s gate.Scope, err error) gate.Scope {
		t.Helper()

		if err != nil {
			t.Fatalf("scope: %v", err)
		}

		return s
	}

	unit := mustScope(gate.UnitScope("acme", "opentofu", "net"))
	unitWithID := mustScope(unit.WithUnitID("ws-net"))

	entry := inventory.Entry{
		LastChanged: heldLockTime(), Namespace: "acme", Tool: "opentofu", Name: "net", UnitID: "ws-net",
		DisplayName: "net", Status: "", ResourceCount: nil, LastRelease: nil, ManualLock: nil,
		Collection: "prod", Labels: map[string]string{},
		Lock: &inventory.Lock{Since: heldLockTime(), Holder: "alice", Operation: "apply"},
	}

	cases := []struct {
		name  string
		scope gate.Scope
		want  bool
	}{
		{"the installation holds every unit", gate.InstallationScope(), true},
		{"the namespace of the unit", gate.NamespaceScope("acme"), true},
		{"another namespace", gate.NamespaceScope("beta"), false},
		{"the collection of the unit", gate.CollectionScope("acme", "prod"), true},
		{"another collection", gate.CollectionScope("acme", "staging"), false},
		{"a collection of the same name in another namespace", gate.CollectionScope("beta", "prod"), false},
		{"the unit by its name", unit, true},
		{"another unit by name", mustScope(gate.UnitScope("acme", "opentofu", "web")), false},
		{"another tool with the same name", mustScope(gate.UnitScope("acme", "pulumi", "net")), false},
		{"the unit by its ID", unitWithID, true},
		{"another unit with the same name and another ID", mustScope(unit.WithUnitID("ws-other")), false},
		{"a blueprint", mustScope(gate.BlueprintScope("base", 1)), false},
		{"a profile", mustScope(gate.ProfileScope("acme", "prf-base")), false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := entry
			if got := inScope(tc.scope, &e); got != tc.want {
				t.Fatalf("inScope(%s) = %t, want %t", tc.scope.Key(), got, tc.want)
			}
		})
	}
}

// heldLockTime is the time when the holder of the lock of the test took it.
func heldLockTime() time.Time {
	return time.UnixMilli(1_760_000_000_000).UTC()
}
