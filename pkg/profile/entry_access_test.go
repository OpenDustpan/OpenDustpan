package profile_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/profile"
)

const (
	idA = "ent-aaaaaaaaaaaaaaaaaaaaaaaaaa"
	idB = "ent-bbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// TestEntryAccess reads the access of each kind of entry.
func TestEntryAccess(t *testing.T) {
	t.Parallel()

	d := mustDoc(t, "schemaVersion: 1\nvalues:\n  r: { $secret: x, $access: read }\n"+
		"  w: { $sealed: eA==, $access: write }\n  d: { $secret: x }\n  p: 1\n  e: { $value: 1 }\n")

	want := []profile.Access{profile.AccessRead, profile.AccessWrite, profile.AccessDefault, "", ""}
	for i, e := range d.Entries() {
		if got := e.EffectiveAccess(); got != want[i] {
			t.Errorf("access of %s = %q, want %q", e.Path, got, want[i])
		}
	}
}

// TestEntryAccessRefusals sends each bad access and each bad ID to the parser.
func TestEntryAccessRefusals(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ doc, text string }{
		"an unknown access":     {"values:\n  a: { $secret: x, $access: admin }\n", "a: "},
		"both accesses":         {"values:\n  a: { $secret: x, $access: [read, write] }\n", "$access"},
		"the default as text":   {"values:\n  a: { $secret: x, $access: read+write (default) }\n", "$access"},
		"an empty access":       {"values:\n  a: { $secret: x, $access: }\n", "$access"},
		"another case":          {"values:\n  a: { $secret: x, $access: Read }\n", "$access"},
		"access of a value":     {"values:\n  a: { $value: x, $access: read }\n", "a: $access needs $secret"},
		"access outside values": {"exports:\n  variables: { $access: read }\n", "$access"},
		"an ID of another form": {"values:\n  a: { $value: 1, $id: ent-1 }\n", "a: "},
		"an ID with capitals":   {"values:\n  a: { $value: 1, $id: " + strings.ToUpper(idA) + " }\n", "a: "},
		"an ID with a new line": {"values:\n  a: { $value: 1, $id: \"" + idA + "\\n\" }\n", "a: "},
		"a list as an ID":       {"values:\n  a: { $value: 1, $id: [" + idA + "] }\n", "a: "},
		"an ID only":            {"values:\n  a: { $id: " + idA + " }\n", "a: "},
		"a bad ID of a block":   {"providers:\n  p: { use: login/x, id: mine }\n", "providers.p: "},
		"one ID on two entries": {
			"values:\n  a: { $value: 1, $id: " + idA + " }\n  b: { $value: 1, $id: " + idA + " }\n",
			"values.a and values.b",
		},
		"one ID on a block and an entry": {
			"providers:\n  p: { use: login/x, id: " + idA + " }\nvalues:\n  a: { $value: 1, $id: " + idA + " }\n",
			"values.a and providers.p",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := profile.ParseDocument([]byte("schemaVersion: 1\n" + tc.doc))
			if !errors.Is(err, profile.ErrInvalid) || !strings.Contains(err.Error(), tc.text) {
				t.Errorf("ParseDocument = %v, want ErrInvalid with %q", err, tc.text)
			}
		})
	}
}

// TestRoutingChangesIgnoreIDs compares two documents that differ only in the IDs.
func TestRoutingChangesIgnoreIDs(t *testing.T) {
	t.Parallel()

	doc := func(entry, block string) *profile.Document {
		return mustDoc(
			t,
			"schemaVersion: 1\nproviders:\n  p: { use: login/x, with: { u: \"${ values.m }\" }"+block+" }\n"+
				"values:\n  m:\n    a: { $value: 1"+entry+" }\n",
		)
	}

	plain, withIDs := doc("", ""), doc(", $id: "+idA, ", id: "+idB)
	if got := profile.RoutingChanges(plain, withIDs); len(got) != 0 {
		t.Errorf("RoutingChanges = %v, want none for the IDs", got)
	}

	if got := profile.RoutingChanges(plain, doc(", $final: true", "")); len(got) != 1 {
		t.Errorf("RoutingChanges = %v, want the changed entry", got)
	}
}
