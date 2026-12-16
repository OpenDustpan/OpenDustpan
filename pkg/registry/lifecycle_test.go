package registry_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/registry"
)

func TestRegistryTransitions(t *testing.T) {
	t.Parallel()
	var entry audit.Entry
	entry.Reason = "broken release"
	states := []registry.State{registry.Published, registry.Deprecated, registry.Retracted, registry.Revoked}
	for i, from := range states {
		for j, to := range states {
			_, changed, err := from.Transition(to, entry)
			if (err == nil) != (j > 0 && j >= i) || changed != (j > i) {
				t.Errorf("%s to %s: changed %t, %v", from, to, changed, err)
			}
		}
	}
	if _, err := registry.ParseState("yanked"); err == nil {
		t.Fatal("accepted unknown state")
	}
}
