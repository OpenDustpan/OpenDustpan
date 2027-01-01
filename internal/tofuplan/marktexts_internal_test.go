package tofuplan

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/planread"
	"opendustpan.org/opendustpan/internal/plansummary"
	"opendustpan.org/opendustpan/pkg/launcher"
)

// TestMarkStopsInsideAChange ends the context during the search in one change. A change
// can hold the whole plan, so the check between two changes is not enough.
func TestMarkStopsInsideAChange(t *testing.T) {
	t.Parallel()

	large := `"` + strings.Repeat("x", largeValue+1) + `"`

	for name, after := range map[string]string{
		"many values":   `[` + strings.Repeat(`"x",`, 1000) + `"x"]`,
		"a large value": large,
	} {
		calls := 0
		m := newTextMarker([][]byte{[]byte("text-1"), []byte("text-2"), []byte("text-3"), []byte("text-4")},
			func() error {
				calls++
				if calls > 3 {
					return context.Canceled
				}

				return nil
			})

		_, err := m.change([]byte(fmt.Sprintf(`{"after":%s,"after_sensitive":false}`, after)), 0)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("%s: change = %v, want context.Canceled", name, err)
		}
	}

	m := newTextMarker([][]byte{[]byte("xxxx")}, func() error { return context.Canceled })
	if m.holds(strings.Repeat("x", largeValue+1)) {
		t.Error("the search in a large value did not stop at the end of the context")
	}

	if m.keyHolds(map[string]any{"xxxx": nil}) {
		t.Error("the search in the keys of a map started after the end of the context")
	}

	if _, isNew := m.mark(1, "xxxx", false, nil); isNew {
		t.Error("the search in the next value started after the end of the context")
	}
}

// TestMaskAddressRefusesALongAddress proves that no search starts in an address that the
// summary refuses, also when the masks would make it short.
func TestMaskAddressRefusesALongAddress(t *testing.T) {
	t.Parallel()

	m := newTextMarker([][]byte{[]byte("xxxx")}, func() error { return nil })

	got, err := m.maskAddress(strings.Repeat("x", planread.MaxAddress))
	if err != nil || got != launcher.MaskText {
		t.Errorf("an address at the limit = %q, %v, want one mask", got, err)
	}

	_, err = m.maskAddress(strings.Repeat("x", planread.MaxAddress+1))
	if !errors.Is(err, plansummary.ErrPlanTooLarge) {
		t.Errorf("a longer address = %v, want ErrPlanTooLarge", err)
	}
}
