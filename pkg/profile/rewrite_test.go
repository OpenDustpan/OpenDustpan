package profile_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/profile"
)

// TestSealKeepsEachValue seals documents whose text the YAML encoder does not write
// back as it was. The values, the routing and the comments stay, also after more
// rewrites.
func TestSealKeepsEachValue(t *testing.T) {
	t.Parallel()

	const sealing = "  s: { $secret: x }\n"

	for name, body := range map[string]string{
		"a folded text with a deeper line":    "values:\n" + sealing + "  a: >\n    x\n      z\n    w\n",
		"a folded text in an export":          "exports:\n  variables:\n    A: >\n      x\n        z\n      w\nvalues:\n" + sealing,
		"a null in a flow map":                "values:\n" + sealing + "  h: { $value: }\n",
		"a null in a block map":               "values:\n" + sealing + "  h:\n    $value:\n",
		"a literal that starts with a tab":    "values:\n" + sealing + "  h:\n    $value: |2\n      \tx\n",
		"a literal that starts with a gap":    "values:\n" + sealing + "  h:\n    $value: |2\n        x\n      y\n",
		"a literal with line ends at the end": "values:\n" + sealing + "  h: |+\n    x\n\n\n  i: 1\n",
		"a head and a foot":                   "# head\n\nvalues:\n  # over s\n" + sealing + "  i: 1 # beside i\n\n# foot\n",
		"a comment under a block": "providers:\n  p:\n    use: login/x\n\n    # under use\n\n  q: { use: login/y }\nvalues:\n" +
			sealing,
		"a comment after a literal": "values:\n  h: |\n    x\n  # after h\n" + sealing,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			before := mustDoc(t, "schemaVersion: 1\n"+body)
			next := before

			for range 3 {
				text, err := mustDoc(t, string(next.Text())).Seal(fakeSeal)
				if err != nil {
					t.Fatalf("Seal: %v", err)
				}

				next = mustDoc(t, string(text))
				checkSameDocument(t, before, next)

				// A new secret makes the next save write the document again.
				next = mustDoc(t, strings.Replace(string(text), "$sealed: ", "$secret: ", 1))
			}
		})
	}
}

func fakeSeal(plain [][]byte) ([][]byte, error) { return plain, nil }

func checkSameDocument(t *testing.T, before, after *profile.Document) {
	t.Helper()

	want, got := before.Entries(), after.Entries()
	if len(want) != len(got) {
		t.Fatalf("%d entries, want %d", len(got), len(want))
	}

	for i := range want {
		if want[i].Path != got[i].Path || !reflect.DeepEqual(want[i].Value, got[i].Value) {
			t.Errorf("%s = %#v, want %#v in\n%s", want[i].Path, got[i].Value, want[i].Value, after.Text())
		}
	}

	// The secret has no ID here, so it always counts as a new one.
	if changes := profile.RoutingChanges(before, after); !slices.Equal(changes, []string{"values.s"}) {
		t.Errorf("RoutingChanges = %v, want values.s in\n%s", changes, after.Text())
	}

	for line := range strings.Lines(string(before.Text())) {
		_, comment, ok := strings.Cut(line, "#")
		if ok && !strings.Contains(string(after.Text()), "#"+strings.TrimRight(comment, "\n")) {
			t.Errorf("the comment %q is gone in\n%s", comment, after.Text())
		}
	}
}
