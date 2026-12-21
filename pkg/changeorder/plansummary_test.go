package changeorder_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/changeorder"
)

func TestZeroPlanValueIsMasked(t *testing.T) {
	t.Parallel()

	var v changeorder.PlanValue

	if v.State() != changeorder.ValueMasked || v.Reason() != changeorder.MaskUnclassified || v.JSON() != nil {
		t.Errorf("zero value = %q, %q, %q; want masked, unclassified and no text", v.State(), v.Reason(), v.JSON())
	}
}

func TestMaskedValueHoldsNoContent(t *testing.T) {
	t.Parallel()

	for _, reason := range []changeorder.MaskReason{
		changeorder.MaskSensitive, changeorder.MaskUnclassified, changeorder.MaskNotStored,
	} {
		v := changeorder.MaskedValue(reason)
		if v.State() != changeorder.ValueMasked || v.Reason() != reason || v.JSON() != nil || v.Size() != 0 {
			t.Errorf("MaskedValue(%q) = %+v; want only the reason", reason, v)
		}
	}
}

func TestShownValue(t *testing.T) {
	t.Parallel()

	text := json.RawMessage(`{"a":12345678901234567890}`)
	v := changeorder.ShownValue(text)
	text[2] = 'b'

	if got := string(v.JSON()); v.State() != changeorder.ValueShown || got != `{"a":12345678901234567890}` {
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
		v := changeorder.ShownValue(json.RawMessage(text))
		if v.State() != changeorder.ValueMasked || v.JSON() != nil {
			t.Errorf("ShownValue(%q) has the state %q; want masked", text, v.State())
		}

		if text != "" && strings.Contains(fmt.Sprintf("%+v", v), text) {
			t.Errorf("ShownValue(%q) keeps the text", text)
		}
	}
}

func TestNeedsAttention(t *testing.T) {
	t.Parallel()

	quiet := map[changeorder.ChangeKind]bool{
		changeorder.ChangeCreate: true, changeorder.ChangeUpdate: true, changeorder.ChangeRead: true,
	}

	for _, kind := range append(changeorder.ChangeKinds(), "", "later-kind") {
		var change changeorder.ResourceChange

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
