package profiletest_test

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/profile"
)

// TestSaveRefusesAForeignInput creates a login block with a flag that reads something
// outside its document, as a caller that holds each action.
func TestSaveRefusesAForeignInput(t *testing.T) {
	t.Parallel()

	const writeB = "  b: { $secret: x, $access: write }\n"

	for name, tc := range map[string]struct{ input, imports, values, text string }{
		"no value":                    {"${ values.gone }", "", "  b: 1\n", "values.gone"},
		"a block":                     {"${ providers.q.token }", "", "  b: 1\n", "providers.q"},
		"an import":                   {`${ imports["i"].values.a }`, "imports: [i]\n", "  b: 1\n", "imports["},
		"$env":                        {`${ $env["values"] }`, "", "  b: 1\n", "$env"},
		"a name after a range":        {"${ 0..providers.q.n }", "", "  b: 1\n", "providers.q"},
		"a name between two comments": {"${ /* ' */ context.unit /* ' */ }", "", "  b: 1\n", "context.unit"},
		"an expression with no end":   {"${ values.b", "", "  b: 1\n", "no end"},
		"no expression":               {"${ values.b + }", "", "  b: 1\n", "does not parse"},
		"a write secret":              {"${ values.b }", "", writeB, "values.b"},
		"a read between two comments": {"${ /* ' */ values.b /* ' */ }", "", writeB, "values.b"},
		"a write one through a value": {"${ values.c }", "", "  c: \"x${ values.b }\"\n" + writeB, "values.b"},
		"a write one in a map":        {"${ values }", "", "  g: { b: { $secret: x, $access: write } }\n", "values.g.b"},
		"a write one through a path of a value": {
			"${ values.m.k }", "", "  m: \"${ values.g }\"\n  g: { k: { $secret: x, $access: write } }\n", "values.g.k",
		},
		"an import through a value": {
			"${ values.c }", "imports: [i]\n", "  c: \"${ values.gone }\"\n", "values.gone",
		},
		"a map with an import": {"${ values.g }", "imports: [i]\n", "  g: { a: 1 }\n", "values.g"},
		"a later expression": {
			"${ values.x }", "imports: [i]\n", "  x: \"${ values.y }\"\n  y: \"${ values.z }\"\n  z: 1\n",
			"values.y in values.x",
		},
		"a later expression with two readers": {
			"${ [values.z, values.x] }", "",
			"  x: \"${ values.y }\"\n  y: \"${ values.w }\"\n  z: \"${ values.y }\"\n  w: 1\n", "values.y in values.x",
		},
		"a later expression through a path below": {
			"${ values.m.k }", "imports: [i]\n",
			"  m: \"${ values.g }\"\n  g: \"${ values.r.k }\"\n  r: { k: good }\n", "values.g in values.m",
		},
		"a later expression in a map": {
			"${ values.x }", "", "  x: \"${ values.m }\"\n  m: { y: \"${ values.z }\" }\n  z: 1\n", "values.m in values.x",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newOpenFixture(t)
			createOpenProfile(t, fx, "i", "schemaVersion: 1\nvalues: { r: { k: other } }\n")

			err := createAdmin(t, fx, "schemaVersion: 1\n"+tc.imports+flaggedBlock(tc.input)+tc.values)
			if !errors.Is(err, profile.ErrInvalid) || !strings.Contains(err.Error(), tc.text) {
				t.Errorf("create = %v, want ErrInvalid with %q", err, tc.text)
			}
		})
	}
}

// createAdmin creates the profile root with doc, as a caller that holds each action.
func createAdmin(t *testing.T, fx openFixture, doc string) error {
	t.Helper()

	_, _, err := fx.svc.Create(t.Context(), openActor("admin"), fx.ns, profile.NewProfile{
		Name: "root", Document: []byte(doc), Reason: "",
	})

	return err
}

// flaggedBlock returns two login blocks and the start of values. The one with the
// flag has input.
func flaggedBlock(input string) string {
	return "providers:\n  q: { use: login/y }\n  p: { use: login/x, allowUntrustedPreviews: true, with: { a: " +
		strconv.Quote(input) + " } }\nvalues:\n"
}

// TestSaveTakesAnInputOfItsDocument creates a login block with a flag that reads
// values of its own document only. The text names other things in quotes and keys.
func TestSaveTakesAnInputOfItsDocument(t *testing.T) {
	t.Parallel()

	const values = "  g: { k: 1 }\n  a: 1\n  m: \"${ values.g }\"\n  providers: a\n  imports: b\n"

	for _, input := range []string{
		"${ values.a }", "${ values.m.k /* one */ }", `${ values.providers + values["imports"] }`, "$${ providers.q }",
	} {
		err := createAdmin(t, newOpenFixture(t), "schemaVersion: 1\n"+flaggedBlock(input)+values)
		if err != nil {
			t.Errorf("create with %s: %v", input, err)
		}
	}
}

// TestSaveOfManyInputsIsFast gives a login block with a flag an expression with many
// reads over many expressions.
func TestSaveOfManyInputsIsFast(t *testing.T) {
	t.Parallel()

	var doc strings.Builder

	doc.WriteString("schemaVersion: 1\n" + flaggedBlock("${ values.x }") + "  one: 1\n  m:\n")

	for i := range 3000 {
		doc.WriteString("    k" + strconv.Itoa(i) + ": \"${ values.one }\"\n")
	}

	doc.WriteString("  x: \"${ [" + strings.Repeat("values.m, ", 300) + "1] }\"\n")

	start := time.Now()

	if err := createAdmin(t, newOpenFixture(t), doc.String()); err != nil {
		t.Fatalf("create: %v", err)
	}

	// The limit is large, for a slow machine.
	took := time.Since(start)
	if took > 20*time.Second {
		t.Errorf("the create took %v", took)
	}

	t.Logf("the create took %v", took)
}
