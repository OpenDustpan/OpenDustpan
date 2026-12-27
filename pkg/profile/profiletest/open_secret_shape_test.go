package profiletest_test

import (
	"reflect"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/profile"
)

// shapeSecret is the value of the secret for which shapeExpression gives a value. For
// each other one it gives null, and then its key is not there.
const (
	shapeSecret     = "on"
	shapeExpression = `'${ values.w.s == "` + shapeSecret + `" ? "2" : nil }'`
)

// shapeForms are what one document can say under the key m, in the flow style of YAML.
func shapeForms() []string {
	return []string{
		"z: 0",
		"z: 0, x: '1'",
		"z: 0, x: null",
		"z: 0, x: " + shapeExpression,
		"z: 0, x: { y: '1' }",
		"z: 0, x: { y: null }",
		"z: 0, x: { y: " + shapeExpression + " }",
		"z: 0, x: { v: '3' }",
		"z: 0, x: { $secret: fixed }",
	}
}

// importAll makes a document import all the documents before it.
func importAll(before []string) []string { return before }

// importLast makes a document import the one before it.
func importLast(before []string) []string { return before[max(0, len(before)-1):] }

// openShapes opens the last of forms with secret as the value of the secret, and returns
// each value that has no secret mark. imports picks the imports of a document from the
// ones before it. The value view shows the whole map m.
func openShapes(
	t *testing.T, forms []string, imports func(before []string) []string, secret string,
) map[string]any {
	t.Helper()

	fx := newOpenFixture(t)
	names := []string{"one", "two", "three", "four"}

	for n, form := range forms {
		name, view := names[n], ""
		if n == len(forms)-1 {
			name, view = "root", "  view: '${ values.m }'\n"
		}

		createOpenProfile(
			t,
			fx,
			name,
			"schemaVersion: 1\nimports: ["+strings.Join(imports(names[:n]), ", ")+"]\nvalues:\n"+
				"  w: { s: { $secret: '"+secret+"', $access: "+profile.AccessWrite+" } }\n  m: { "+form+" }\n"+view,
		)
	}

	_, data := openRef(t, fx)

	open := map[string]any{}

	for path, value := range data.Values {
		if !data.Secrets[path] {
			open[path] = value
		}
	}

	return open
}

// shapesAfter returns each combination of three forms that starts with first.
func shapesAfter(first string) [][]string {
	all := shapeForms()
	out := make([][]string, 0, len(all)*len(all))

	for _, second := range all {
		for _, third := range all {
			out = append(out, []string{first, second, third})
		}
	}

	return out
}

// TestAnOpenShowsNothingOfASecret opens each combination of three documents with two
// values of a secret. With one of them, an expression that reads the secret gives null. A
// value with no secret mark must be the same in both opens, and be there in both.
func TestAnOpenShowsNothingOfASecret(t *testing.T) {
	t.Parallel()

	for _, first := range shapeForms() {
		t.Run(first, func(t *testing.T) {
			t.Parallel()

			for _, forms := range shapesAfter(first) {
				for name, imports := range map[string]func([]string) []string{"all": importAll, "chain": importLast} {
					on, off := openShapes(t, forms, imports, shapeSecret), openShapes(t, forms, imports, "off")
					if !reflect.DeepEqual(on, off) {
						t.Errorf("%q, imports %s: the values with no mark are %v and %v", forms, name, on, off)
					}
				}
			}
		})
	}
}

// TestAnOpenMarksNoPlainShape opens documents whose map m depends on no secret, or in
// which a plain value replaced the secret one. The map has no mark.
func TestAnOpenMarksNoPlainShape(t *testing.T) {
	t.Parallel()

	for _, forms := range [][]string{
		{"z: 0, x: '1'", "z: 0, x: { y: '1' }"},
		{"z: 0, x: '1'", "z: 0, x: null"},
		{"z: 0, x: " + shapeExpression, "z: 0, x: '1'"},
		{"z: 0, x: " + shapeExpression, "z: 0, x: null"},
		{"z: 0, x: { y: " + shapeExpression + " }", "z: 0, x: '1'"},
	} {
		for _, secret := range []string{shapeSecret, "off"} {
			if _, ok := openShapes(t, forms, importAll, secret)["view"]; !ok {
				t.Errorf("%q, secret %q: the map has the mark of a secret", forms, secret)
			}
		}
	}
}

// TestAnOpenMarksNoReadOfAPlainValue puts a plain value under a key for which the import
// computes a value from a secret. A read of the plain value alone has no mark.
func TestAnOpenMarksNoReadOfAPlainValue(t *testing.T) {
	t.Parallel()

	for _, secret := range []string{shapeSecret, "off"} {
		fx := newOpenFixture(t)

		createOpenProfile(t, fx, "base", "schemaVersion: 1\nvalues:\n"+
			"  w: { s: { $secret: '"+secret+"', $access: "+profile.AccessWrite+" } }\n  m: { x: "+shapeExpression+" }\n")
		createOpenProfile(t, fx, "root", "schemaVersion: 1\nimports: [base]\nvalues:\n"+
			"  m: { x: { y: '1' } }\n  part: '${ values.m.x.y }'\n")

		_, data := openRef(t, fx)

		if data.Values["part"] != "1" || data.Secrets["part"] {
			t.Errorf("secret %q: part = %v, secret mark %t, want 1 with no mark",
				secret, data.Values["part"], data.Secrets["part"])
		}
	}
}
