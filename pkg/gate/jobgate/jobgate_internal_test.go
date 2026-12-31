package jobgate

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
)

// TestGatesOfRefusesAnOwnerRequirementOutsideTheChain sends a unit-owner
// requirement straight to gatesOf. The default reader cannot make such a
// requirement, so only an internal test can reach this guard.
func TestGatesOfRefusesAnOwnerRequirementOutsideTheChain(t *testing.T) {
	t.Parallel()

	unit, err := gate.UnitScope("acme", "opentofu", "web")
	if err != nil {
		t.Fatal(err)
	}

	unit, err = unit.WithUnitID("u-web")
	if err != nil {
		t.Fatal(err)
	}

	chain := []gate.Scope{gate.InstallationScope(), gate.NamespaceScope("acme"), unit}
	for _, name := range []gate.RequirementName{
		gate.ScopedDefaultRequirement(gate.CollectionScope("acme", "prod")),
		gate.ScopedDefaultRequirement(gate.NamespaceScope("other")),
		gate.ScopedDefaultRequirement(gate.InstallationScope()),
	} {
		t.Run(string(name), func(t *testing.T) {
			t.Parallel()

			var r gate.Requirement
			r.Name, r.Count, r.Approvers.UnitOwners = name, 1, true
			got, err := gatesOf([]gate.Requirement{r}, chain)
			if !errors.Is(err, gate.ErrUnavailable) || got != nil {
				t.Fatalf("gatesOf = %+v, %v, want ErrUnavailable", got, err)
			}
		})
	}
}

// TestGatesOfRefusesAnEmptyMachineID sends an empty machine ID straight to
// gatesOf, as if the validation of the stored default were missing.
func TestGatesOfRefusesAnEmptyMachineID(t *testing.T) {
	t.Parallel()

	var r gate.Requirement
	r.Name, r.Count = gate.DefaultRequirement(), 1
	r.Approvers.MachineIDs = []string{"prn-machine", ""}

	got, err := gatesOf([]gate.Requirement{r}, []gate.Scope{gate.InstallationScope()})
	if !errors.Is(err, gate.ErrUnavailable) || got != nil {
		t.Fatalf("gatesOf = %+v, %v, want ErrUnavailable", got, err)
	}
}

// TestGatesOfKeepsHumansOnly checks the requirement that the job stores.
func TestGatesOfKeepsHumansOnly(t *testing.T) {
	t.Parallel()

	const id = "prn-machine"

	var r gate.Requirement
	r.Name, r.Count = gate.DefaultRequirement(), 1
	r.Approvers.MachineIDs, r.Approvers.HumansOnly = []string{id}, true

	got, err := gatesOf([]gate.Requirement{r}, []gate.Scope{gate.InstallationScope()})
	if err != nil || len(got) != 1 || !got[0].NamesMachine(id) || got[0].AcceptsMachine(id) {
		t.Fatalf("gatesOf = %+v, %v, want a named machine that cannot approve", got, err)
	}
}
