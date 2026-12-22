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
	if got := routingChanges(plain, withIDs); len(got) != 0 {
		t.Errorf("RoutingChanges = %v, want none for the IDs", got)
	}

	if got := routingChanges(plain, doc(", $final: true", "")); len(got) != 1 {
		t.Errorf("RoutingChanges = %v, want the changed entry", got)
	}
}

// TestFlagRefusals sends each flag that does not fit to the parser.
func TestFlagRefusals(t *testing.T) {
	t.Parallel()

	const (
		previews = "$allowUntrustedPreviews: true"
		applies  = "$allowReviewUnitApplies: true"
		block    = "providers:\n  q: { use: login/y }\n  p: { use: login/x, allowUntrustedPreviews: true, "
	)

	for name, tc := range map[string]struct{ doc, text string }{
		"previews on a write secret":     {"values:\n  a: { $secret: x, $access: write, " + previews + " }\n", "a: "},
		"previews with no access":        {"values:\n  a: { $secret: x, " + previews + " }\n", "a: "},
		"previews on a value":            {"values:\n  a: { $value: x, " + previews + " }\n", "a: "},
		"applies on a read secret":       {"values:\n  a: { $secret: x, $access: read, " + applies + " }\n", "a: "},
		"applies with no access":         {"values:\n  a: { $secret: x, " + applies + " }\n", "a: "},
		"a flag that is false":           {"values:\n  a: { $secret: x, $access: read, $allowUntrustedPreviews: false }\n", "a: "},
		"a flag as text":                 {"values:\n  a: { $secret: x, $access: read, $allowUntrustedPreviews: \"true\" }\n", "a: "},
		"a block with a false flag":      {"providers:\n  p: { use: login/x, allowUntrustedPreviews: false }\n", "providers.p"},
		"a block with the apply flag":    {"providers:\n  p: { use: login/x, allowReviewUnitApplies: true }\n", "$access: write"},
		"a block that reads no value":    {block + "with: { a: \"${ values.gone }\" } }\n", "values.gone"},
		"a block that names a block":     {block + "login: q }\n", "the block q"},
		"a block that reads a block":     {block + "with: { a: \"${ providers.q.token }\" } }\n", "providers.q"},
		"a block that reads an import":   {block + "with: { a: \"${ imports[\\\"i\\\"].values.a }\" } }\n", "imports["},
		"a block that reads $env":        {block + "with: { a: \"${ $env[\\\"values\\\"] }\" } }\n", "$env"},
		"a block with a comment":         {block + "with: { a: \"${ values.b /* x */ }\" } }\nvalues: { b: 1 }\n", "comment"},
		"a block that reads a write one": {block + "with: { a: \"${ values.b }\" } }\nvalues:\n  b: { $secret: x, $access: write }\n", "values.b"},
		"a write one through a value": {
			block + "with: { a: \"${ values.c }\" } }\nvalues:\n  c: \"x${ values.b }\"\n  b: { $secret: x, $access: write }\n",
			"values.b",
		},
		"a write one in a map": {
			block + "with: { a: \"${ values }\" } }\nvalues:\n  g: { b: { $secret: x, $access: write } }\n", "values.g.b",
		},
		"a write one through a path of a value": {
			block + "with: { a: \"${ values.m.k }\" } }\nvalues:\n  m: \"${ values.g }\"\n" +
				"  g: { k: { $secret: x, $access: write } }\n", "values.g.k",
		},
		"an import through a value": {
			block + "with: { a: \"${ values.c }\" } }\nimports: [i]\nvalues: { c: \"${ values.gone }\" }\n", "values.gone",
		},
		"a map with an import": {
			block + "with: { a: \"${ values.g }\" } }\nimports: [i]\nvalues: { g: { a: 1 } }\n", "values.g",
		},
		"padding bits in the base64": {"values:\n  a: { $sealed: eB== }\n", "base64"},
		"a line end in the base64":   {"values:\n  a: { $sealed: \"eA=\\n=\" }\n", "base64"},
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

// TestFlagsThatFit reads a flag of each kind.
func TestFlagsThatFit(t *testing.T) {
	t.Parallel()

	d := mustDoc(t, "schemaVersion: 1\nproviders:\n  p: { use: login/x, allowUntrustedPreviews: true, "+
		"with: { a: \"a ${ values.g.a + 'providers.x' }\" } }\nvalues:\n  g: { a: \"${ values.r }\" }\n"+
		"  r: { $secret: x, $access: read, $allowUntrustedPreviews: true }\n"+
		"  w: { $secret: x, $access: write, $allowReviewUnitApplies: true }\n")

	entries, blocks := d.Entries(), d.LoginBlocks()
	if !entries[1].AllowUntrustedPreviews || entries[1].AllowReviewUnitApplies || !entries[2].AllowReviewUnitApplies ||
		entries[2].AllowUntrustedPreviews || !blocks[0].AllowUntrustedPreviews {
		t.Errorf("entries = %+v, blocks = %+v", entries, blocks)
	}
}

// TestWarnings counts the secrets with no access.
func TestWarnings(t *testing.T) {
	t.Parallel()

	const three = "  a: { $secret: x }\n  b: { $secret: x }\n  c: { $secret: x }\n  p: 1\n"

	for doc, want := range map[string]string{
		three + "  w: { $secret: x, $access: write }\n":              "3 entries have no access. Plans receive them.",
		"  a: { $secret: x }\n  w: { $secret: x, $access: write }\n": "1 entry has no access. Plans receive it.",
		three + "  r: { $secret: x, $access: read }\n":               "",
		"  p: 1\n  w: { $secret: x, $access: write }\n":              "",
	} {
		text := ""
		for _, w := range profile.Warnings(mustDoc(t, "schemaVersion: 1\nvalues:\n"+doc).Entries()) {
			text += w.Message
		}

		if text != want {
			t.Errorf("Warnings(%q) = %q, want %q", doc, text, want)
		}
	}
}

// TestFlagOfAnEntryWithNoID compares two stored documents whose entries have no
// ID. Nothing shows that they are the same entry, so the flag is a change.
func TestFlagOfAnEntryWithNoID(t *testing.T) {
	t.Parallel()

	doc := mustDoc(t, "schemaVersion: 1\nvalues:\n  a: { $sealed: eA==, $access: read, $allowUntrustedPreviews: true }\n")

	got := profile.FlagChanges(doc, doc, profile.Arrival{Plain: nil, NoID: nil})
	if len(got) != 1 || got[0] != "values.a" {
		t.Errorf("FlagChanges = %v, want values.a", got)
	}
}
