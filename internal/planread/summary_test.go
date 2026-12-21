package planread_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/planread"
	"opendustpan.org/opendustpan/pkg/changeorder"
)

// newChange returns a change with an address and a kind.
func newChange(address string, kind changeorder.ChangeKind) changeorder.ResourceChange {
	var c changeorder.ResourceChange

	c.Address, c.Kind = address, kind

	return c
}

func TestSummaryPutsAttentionFirst(t *testing.T) {
	t.Parallel()

	var s planread.Summary

	moved := newChange("d", changeorder.ChangeUpdate)
	moved.MovedFrom = "c"

	for _, c := range []changeorder.ResourceChange{
		newChange("a", changeorder.ChangeCreate), newChange("b", changeorder.ChangeDelete),
		newChange("c", changeorder.ChangeUpdate), moved, newChange("e", changeorder.ChangeUnknown),
	} {
		if err := s.Add(c, planread.Compare(planread.Absent(), planread.Unknown())); err != nil {
			t.Fatalf("Add: %v", err)
		}
	}

	var order strings.Builder

	changes := s.Changes()
	for i := range changes {
		order.WriteString(changes[i].Address)

		if changes[i].UnknownValues != 1 || len(changes[i].Values) != 1 {
			t.Errorf("%s has %d unknown values; want 1", changes[i].Address, changes[i].UnknownValues)
		}
	}

	if order.String() != "bdeac" {
		t.Errorf("order = %s, want bdeac", order.String())
	}
}

func TestSummaryLimits(t *testing.T) {
	t.Parallel()

	var none planread.Values

	long := newChange("a", changeorder.ChangeMove)
	long.MovedFrom = strings.Repeat("x", 4097)

	for name, c := range map[string]changeorder.ResourceChange{
		"no address":              newChange("", changeorder.ChangeCreate),
		"a long address":          newChange(strings.Repeat("x", 4097), changeorder.ChangeCreate),
		"a long previous address": long,
	} {
		var s planread.Summary

		if err := s.Add(c, none); !errors.Is(err, changeorder.ErrPlanFormat) || len(s.Changes()) != 0 {
			t.Errorf("%s: Add = %v; want a format error", name, err)
		}
	}

	var changes, values planread.Summary

	for range changeorder.MaxSummaryChanges {
		if err := changes.Add(newChange("a", changeorder.ChangeCreate), none); err != nil {
			t.Fatalf("Add below the limit: %v", err)
		}
	}

	err := changes.Add(newChange("a", changeorder.ChangeCreate), none)
	if !errors.Is(err, changeorder.ErrPlanTooLarge) {
		t.Errorf("Add above the limit of changes = %v; want too large", err)
	}

	full := none
	full.List = make([]changeorder.ValueChange, planread.MaxListed)

	if err := values.Add(newChange("a", changeorder.ChangeCreate), full); err != nil {
		t.Errorf("Add at the limit of values = %v", err)
	}

	full.List = full.List[:1]

	if err := values.Add(newChange("a", changeorder.ChangeCreate), full); !errors.Is(err, changeorder.ErrPlanTooLarge) {
		t.Errorf("Add above the limit of values = %v; want too large", err)
	}
}
