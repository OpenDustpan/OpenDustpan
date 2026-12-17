package registry_test

import (
	"errors"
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
	_, _, err := registry.Retracted.Transition(registry.Deprecated, entry)
	if !errors.Is(err, registry.ErrReverseMove) || !errors.Is(err, registry.ErrInvalid) {
		t.Fatalf("reverse move: %v", err)
	}
	if _, _, err = registry.Revoked.Transition(registry.Retracted, entry); !errors.Is(err, registry.ErrRevoked) {
		t.Fatalf("move out of revoked: %v", err)
	}
	if _, err := registry.ParseState("yanked"); err == nil {
		t.Fatal("accepted unknown state")
	}
}

// TestRegistryCheckTarget checks the allowlist of target states for each
// kind: a provider and a module have no yank, a plugin has all three moves,
// and an unknown kind or target is refused.
func TestRegistryCheckTarget(t *testing.T) {
	t.Parallel()

	cases := []struct {
		kind registry.Kind
		to   registry.State
		want error
	}{
		{registry.KindProvider, registry.Deprecated, nil},
		{registry.KindProvider, registry.Retracted, registry.ErrYankUnsupported},
		{registry.KindProvider, registry.Revoked, nil},
		{registry.KindModule, registry.Deprecated, nil},
		{registry.KindModule, registry.Retracted, registry.ErrYankUnsupported},
		{registry.KindModule, registry.Revoked, nil},
		{registry.KindPlugin, registry.Deprecated, nil},
		{registry.KindPlugin, registry.Retracted, nil},
		{registry.KindPlugin, registry.Revoked, nil},
		{registry.KindPlugin, registry.Published, registry.ErrInvalid},
		{registry.KindProvider, registry.Published, registry.ErrInvalid},
		{registry.Kind("chart"), registry.Revoked, registry.ErrInvalid},
		{registry.Kind(""), registry.Deprecated, registry.ErrInvalid},
	}

	for _, tc := range cases {
		var m registry.Move

		m.Address.Kind, m.Target = tc.kind, tc.to

		err := m.CheckTarget()
		if (tc.want == nil) != (err == nil) || (tc.want != nil && !errors.Is(err, tc.want)) {
			t.Errorf("%s to %s: %v, want %v", tc.kind, tc.to, err, tc.want)
		}
	}
}
