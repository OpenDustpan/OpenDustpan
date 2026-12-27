package gate

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// refOf returns the reference of a unit with the stable ID id.
func refOf(t *testing.T, tool, ns, name, id string) identity.Object {
	t.Helper()

	obj, err := identity.UnitObject(tool, namespace.Name(ns), name)
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	return obj.WithUnitID(id)
}

// TestSameUnitIDComparesNoName proves that two references are one unit only with the
// same stable ID, namespace and tool, and that the name does not count.
//
// Removal test: remove a comparison of sameUnitID.
func TestSameUnitIDComparesNoName(t *testing.T) {
	t.Parallel()

	held := refOf(t, "pulumi", "acme", "web/prod", "stk-a")

	for name, tc := range map[string]struct {
		a, b identity.Object
		want bool
	}{
		"renamed":           {held, refOf(t, "pulumi", "acme", "web/live", "stk-a"), true},
		"new unit, name":    {held, refOf(t, "pulumi", "acme", "web/prod", "stk-b"), false},
		"another namespace": {held, refOf(t, "pulumi", "other", "web/prod", "stk-a"), false},
		"another tool":      {held, refOf(t, "opentofu", "acme", "web", "stk-a"), false},
		"no ID":             {held.WithUnitID(""), held.WithUnitID(""), false},
	} {
		if got := sameUnitID(tc.a, tc.b); got != tc.want {
			t.Errorf("sameUnitID, %s = %v, want %v", name, got, tc.want)
		}
	}
}

// TestMemoKeepsTwoUnitsWithOneName proves that the facts of a renamed unit never answer
// for a new unit with the old name in one call.
//
// Removal test: remove the stable ID from memoKey.
func TestMemoKeepsTwoUnitsWithOneName(t *testing.T) {
	t.Parallel()

	a, b := refOf(t, "pulumi", "acme", "web/prod", "stk-a"), refOf(t, "pulumi", "acme", "web/prod", "stk-b")
	if memoKey(a) == memoKey(b) {
		t.Fatalf("memoKey = %q for two units", memoKey(a))
	}
}

// TestOneStableIDRefusesAnotherID sends the references straight to the check, as if
// the check at the read of the source had not run.
//
// Removal test: remove the comparison in oneStableID.
func TestOneStableIDRefusesAnotherID(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		known, named, want string
		err                error
	}{
		"the same ID":          {"stk-a", "stk-a", "stk-a", nil},
		"the source has it":    {"stk-a", "", "stk-a", nil},
		"the reference has it": {"", "stk-a", "stk-a", nil},
		"no ID":                {"", "", "", nil},
		"another ID":           {"stk-b", "stk-a", "", ErrUnavailable},
	} {
		got, err := oneStableID(
			refOf(t, "pulumi", "acme", "web/prod", tc.known), refOf(t, "pulumi", "acme", "web/prod", tc.named),
		)
		if got != tc.want || !errors.Is(err, tc.err) {
			t.Errorf("oneStableID, %s = %q, %v, want %q, %v", name, got, err, tc.want, tc.err)
		}
	}
}
