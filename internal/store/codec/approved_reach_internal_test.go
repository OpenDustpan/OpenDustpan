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
