package codec

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
)

// TestParseApprovedObjectRejects sends hostile targets to the object parser
// alone, as if the encode check and the canonical text check had failed. A
// unit or a collection by name only, with no stable ID, is refused.
func TestParseApprovedObjectRejects(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"pulumi:team/a",
		"opentofu:team/a",
		"team/blue",
		"unit:stk-x",
		"unit:stk-x:team/blue",
		"collection:col-x:pulumi:team/a",
		"unit:col-x:pulumi:team/a",
		"unit:stk-canary/:pulumi:team/a",
		"unit:ws-x:pulumi:team/a",
		"unit:stk-x:opentofu:team/a",
		"unit:stk-x:terraform:team/a",
		"",
	} {
		obj, err := parseApprovedObject(text)
		if !errors.Is(err, access.ErrInvalid) || obj.String() != "" {
			t.Errorf("parseApprovedObject(%q) = %q, %v, want ErrInvalid", text, obj.String(), err)
		}
	}
}

// TestParseApprovedObjectKeepsStableID checks that the parser gives the
// stable ID of the text, not an ID of the name.
func TestParseApprovedObjectKeepsStableID(t *testing.T) {
	t.Parallel()
	unit, err := parseApprovedObject("unit:stk-2new:pulumi:team/a")
	if err != nil || unit.UnitID() != "stk-2new" || unit.String() != "pulumi:team/a" {
		t.Fatalf("unit = %q %q, %v", unit.String(), unit.UnitID(), err)
	}
	col, err := parseApprovedObject("collection:col-2new:team/blue")
	if err != nil || col.CollectionID() != "col-2new" || col.String() != "team/blue" {
		t.Fatalf("collection = %q %q, %v", col.String(), col.CollectionID(), err)
	}
}

// TestCheckReachUTF8 sends invalid UTF-8 to the UTF-8 check alone, as if the
// canonical text check had failed.
func TestCheckReachUTF8(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"\xff", `[["unit:read","alpha` + "\xc3" + `"]]`, "\xed\xa0\x80"} {
		if err := checkReachUTF8(text); !errors.Is(err, access.ErrInvalid) {
			t.Errorf("checkReachUTF8(%q) = %v, want ErrInvalid", text, err)
		}
	}
	if err := checkReachUTF8(`[["unit:read","é"]]`); err != nil {
		t.Errorf("checkReachUTF8 of valid text = %v", err)
	}
}

// TestParseStableTargetRejectsKindMismatch sends a unit reference with the
// collection kind and a collection reference with the unit kind to the
// stable target parser alone.
func TestParseStableTargetRejectsKindMismatch(t *testing.T) {
	t.Parallel()
	for _, c := range [][2]string{
		{"unit", "col-x:team/blue"},
		{"unit", "stk-x:team/blue"},
		{"collection", "col-x:pulumi:team/a"},
	} {
		if obj, err := parseStableTarget(c[0], c[1]); !errors.Is(err, access.ErrInvalid) || obj.String() != "" {
			t.Errorf("parseStableTarget(%q, %q) = %q, %v, want ErrInvalid", c[0], c[1], obj.String(), err)
		}
	}
}
