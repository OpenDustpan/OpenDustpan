package profiletest_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/profile"
)

// TestReadShowsTheAccessOfAnExpression reads a revision and compares the access of
// each entry. The read computes no expression.
func TestReadShowsTheAccessOfAnExpression(t *testing.T) {
	t.Parallel()

	const (
		w = "  w: { $secret: " + openSecret + ", $access: write }\n"
		r = "  r: { $secret: " + openSecret + ", $access: read }\n"
	)

	for name, tc := range map[string]struct {
		doc  string
		want map[string]string
	}{
		"plain values": {"values:\n  a: 1\n  b: '${ values.a }'\n", map[string]string{"a": "", "b": ""}},
		"a write secret": {
			"values:\n" + w + "  x: 'k=${ values.w }'\n", map[string]string{"w": "write", "x": "write"},
		},
		"a write secret before a plain value": {
			"values:\n" + w + "  p: eu\n  x: '${ values.w }-${ values.p }'\n", map[string]string{"x": "write"},
		},
		"a secret with no access": {
			"values:\n  s: { $secret: " + openSecret + " }\n  x: '${ values.s }'\n",
			map[string]string{"x": profile.AccessDefault},
		},
		"both": {
			"values:\n" + w + r + "  x: '${ values.r }${ values.w }'\n", map[string]string{"x": profile.AccessNone},
		},
		"a path under another expression": {
			"values:\n  g:\n    k: { $secret: " + openSecret + ", $access: write }\n" +
				"  m: '${ values.g }'\n  x: '${ values.m.k }'\n",
			map[string]string{"m": "write", "x": "write"},
		},
		"a key that the expression makes": {
			"values:\n" + w + "  k: w\n  x: '${ values[values.k] }'\n", map[string]string{"x": profile.AccessUnknown},
		},
		"the whole tree with both": {
			"values:\n" + w + r + "  x: '${ len(values) }'\n", map[string]string{"x": profile.AccessNone},
		},
		"a map with a later expression": {
			"values:\n" + w + "  g:\n    k: { $secret: " + openSecret + ", $access: read }\n" +
				"    l: '${ values.w }'\n  x: '${ values.g }'\n",
			map[string]string{"x": profile.AccessNone},
		},
		"a value of an import": {
			"imports: [base]\nvalues:\n  x: '${ values.other }'\n  y: '${ values.x }'\n",
			map[string]string{"x": profile.AccessUnknown, "y": profile.AccessUnknown},
		},
		"a map that an import can extend": {
			"imports: [base]\nvalues:\n  g: { a: 1 }\n  x: '${ values.g }'\n  y: '${ values.g.a }'\n",
			map[string]string{"x": profile.AccessUnknown, "y": ""},
		},
		"a later expression": {
			"imports: [base]\nvalues:\n  a: 1\n  x: '${ values.y }'\n  y: '${ values.a }'\n",
			map[string]string{"x": profile.AccessUnknown, "y": ""},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newOpenFixture(t)
			createOpenProfile(t, fx, "base", "schemaVersion: 1\nvalues:\n  other: 1\n")
			createOpenProfile(t, fx, "root", "schemaVersion: 1\n"+tc.doc)

			v, err := fx.svc.Read(t.Context(), openActor("reader"),
				profile.Target{Namespace: fx.ns, Ref: profile.RefByName("root")},
				profile.ReadOptions{Fresh: nil, Revision: 0, Tag: "", Reveal: false})
			if err != nil {
				t.Fatalf("Read: %v", err)
			}

			got := map[string]string{}
			for i := range v.Entries {
				got[v.Entries[i].Path] = v.Entries[i].EffectiveAccess()
			}

			for path, want := range tc.want {
				if access, ok := got[path]; !ok || access != want {
					t.Errorf("%s: access %q (in the read: %t), want %q", path, access, ok, want)
				}
			}
		})
	}
}
