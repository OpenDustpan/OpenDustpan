package sqlite_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

// TestSharingRuleWithAnUnknownMark proves that each read leaves out a rule that
// has an output with a secret mark that is not 0 or 1. A read of the mark as
// plain would share the output.
func TestSharingRuleWithAnUnknownMark(t *testing.T) {
	t.Parallel()

	s, path := openOutputShare(t)
	ensureNamespace(t, s, "acme")

	shares, err := outputshare.OnlyNamed([]string{"zone"}, nil)
	if err != nil {
		t.Fatalf("OnlyNamed: %v", err)
	}

	producer := identity.NamespaceObject("acme")
	rule := outputshare.Rule{
		CreatedAt: time.UnixMilli(1_700_000_000_000).UTC(), ID: "rule-001", CreatedBy: "tester", Producer: producer,
		Consumer: outputshare.Consumer{Kind: outputshare.ConsumerNamespace, Namespace: "acme", ID: ""},
		Shares:   shares, Version: 1,
	}
	plantRuleRow(t, path, rule)
	plantRuleOutput(t, path, []any{"acme", string(rule.ID), "zone", 0})

	placement := func(name, id string) outputshare.Placement {
		unit, unitErr := identity.UnitObject("opentofu", "acme", name)
		if unitErr != nil {
			t.Fatalf("UnitObject: %v", unitErr)
		}

		return outputshare.Placement{Unit: unit.WithUnitID(id), Collection: identity.Object{}}
	}

	store := s.OutputSharingStore()
	reads := func() [3]int {
		var found [3]int

		if got, getErr := store.Get(t.Context(), producer, rule.ID); getErr == nil && got.ID == rule.ID {
			found[0] = 1
		}

		listed, listErr := store.List(t.Context(), producer)
		if listErr != nil {
			t.Fatalf("List: %v", listErr)
		}

		covering, findErr := store.Find(t.Context(), placement("network", "ws-1"), placement("web", "ws-2"))
		if findErr != nil && !errors.Is(findErr, outputshare.ErrNoRule) {
			t.Fatalf("Find: %v", findErr)
		}

		found[1], found[2] = len(listed), len(covering)

		return found
	}

	if got := reads(); got != [3]int{1, 1, 1} {
		t.Fatalf("Get, List and Find give %v rules before the damage, want 1 each", got)
	}

	plantRuleOutput(t, path, []any{"acme", string(rule.ID), "vpc_id", 2})

	if got := reads(); got != [3]int{0, 0, 0} {
		t.Errorf("Get, List and Find give %v rules with an unknown mark, want none", got)
	}
}
