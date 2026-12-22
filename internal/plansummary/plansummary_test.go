package plansummary_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/plansummary"
)

func TestZeroPlanValueIsMasked(t *testing.T) {
	t.Parallel()

	var v plansummary.PlanValue

	if v.State() != plansummary.ValueMasked || v.Reason() != plansummary.MaskUnclassified || v.JSON() != nil {
		t.Errorf("zero value = %q, %q, %q; want masked, unclassified and no text", v.State(), v.Reason(), v.JSON())
	}
}

func TestMaskedValueHoldsNoContent(t *testing.T) {
	t.Parallel()

	for _, reason := range []plansummary.MaskReason{
		plansummary.MaskSensitive, plansummary.MaskUnclassified, plansummary.MaskNotStored,
	} {
		v := plansummary.MaskedValue(reason)
		if v.State() != plansummary.ValueMasked || v.Reason() != reason || v.JSON() != nil || v.Size() != 0 {
			t.Errorf("MaskedValue(%q) = %+v; want only the reason", reason, v)
		}
	}
}

func TestShownValue(t *testing.T) {
	t.Parallel()

	text := json.RawMessage(`{"a":12345678901234567890}`)
	v := plansummary.ShownValue(text)
	text[2] = 'b'

	if got := string(v.JSON()); v.State() != plansummary.ValueShown || got != `{"a":12345678901234567890}` {
		t.Errorf("shown value = %q, %s; want the text as it was", v.State(), got)
	}

	v.JSON()[2] = 'c'

	if got := string(v.JSON()); !strings.Contains(got, `"a"`) {
		t.Errorf("shown value = %s; a caller changed it", got)
	}
}

func TestShownValueMasksBadText(t *testing.T) {
	t.Parallel()

	for _, text := range []string{"", "hunter-two", `{"a":`, `1 2`} {
		v := plansummary.ShownValue(json.RawMessage(text))
		if v.State() != plansummary.ValueMasked || v.JSON() != nil {
			t.Errorf("ShownValue(%q) has the state %q; want masked", text, v.State())
		}

		if text != "" && strings.Contains(fmt.Sprintf("%+v", v), text) {
			t.Errorf("ShownValue(%q) keeps the text", text)
		}
	}
}

func TestNeedsAttention(t *testing.T) {
	t.Parallel()

	quiet := map[plansummary.ChangeKind]bool{
		plansummary.ChangeCreate: true, plansummary.ChangeUpdate: true, plansummary.ChangeRead: true,
	}

	for _, kind := range append(plansummary.ChangeKinds(), "", "later-kind") {
		var change plansummary.ResourceChange

		change.Kind = kind
		if got := change.NeedsAttention(); got == quiet[kind] {
			t.Errorf("NeedsAttention of %q = %t", kind, got)
		}

		change.MovedFrom = "old"
		if !change.NeedsAttention() {
			t.Errorf("a moved %q needs no attention", kind)
		}

		change.MovedFrom, change.Importing = "", true
		if !change.NeedsAttention() {
			t.Errorf("an importing %q needs no attention", kind)
		}
	}
}
