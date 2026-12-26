package profiletest_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/profile"
)

// unitBlock is a document with one block that reads the outputs of units. The
// text body is the block after its "use" key, in YAML flow style.
func unitBlock(body string) string {
	return "schemaVersion: 1\nproviders:\n  net: { use: outputs/opendustpan, " + body + " }\n"
}

// unitsOf is a document whose block has the text units under with.units.
func unitsOf(units string) string { return unitBlock("with: { units: " + units + " }") }

// unitReadOf is a document whose block has one unit, with the YAML texts unit and outputs.
func unitReadOf(unit, outputs string) string {
	return unitsOf("{ core: { unit: " + unit + ", outputs: " + outputs + " } }")
}

// manyUnits is a map of n units, and manyNames is a list of n output names.
func manyUnits(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "k%d: { unit: \"opentofu:acme/w%d\", outputs: [a] }, ", i, i)
	}

	return "{ " + b.String() + "}"
}

func manyNames(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "o%d, ", i)
	}

	return "[" + b.String() + "]"
}

const (
	goodUnit = `"opentofu:acme/network"`
	goodRead = `{ unit: "opentofu:acme/network", outputs: [vpc_id] }`
)

// TestUnitOutputsInputs sends each document to a create and to a save.
func TestUnitOutputsInputs(t *testing.T) {
	t.Parallel()

	// want is a part of the error, or empty for a document that is valid.
	for name, tc := range map[string]struct{ doc, want string }{
		"one unit":                 {unitReadOf(goodUnit, "[vpc_id]"), ""},
		"a unit of the Pulumi CLI": {unitReadOf(`"pulumi:acme/app/dev"`, `[url, "a name.with-other/letters"]`), ""},
		"a timeout":                {unitBlock("timeout: 15s, with: { units: { core: " + goodRead + " } }"), ""},
		"most units":               {unitsOf(manyUnits(20)), ""},
		"most names":               {unitReadOf(goodUnit, manyNames(100)), ""},
		"longest key":              {unitsOf("{ " + strings.Repeat("k", 64) + ": " + goodRead + " }"), ""},
		"longest name":             {unitReadOf(goodUnit, "["+strings.Repeat("n", 256)+"]"), ""},
		"another provider":         {"schemaVersion: 1\nproviders:\n  v: { use: login/vault, role: a }\n", ""},

		"a flag": {
			unitBlock("allowUntrustedPreviews: true, with: { units: { core: " + goodRead + " } }"),
			`providers.net: the key "allowUntrustedPreviews"`,
		},
		"a login": {unitBlock("login: v, with: { units: { core: " + goodRead + " } }"), `the key "login"`},
		"a mark that nothing reads": {
			unitBlock("neverStore: true, with: { units: { core: " + goodRead + " } }"), "providers.net.neverStore is not supported on this block yet",
		},
		"a flag on the unit": {
			unitsOf(`{ core: { unit: "opentofu:acme/network", outputs: [a], allowUntrustedPreviews: true } }`),
			`providers.net.with.units.core: the key "allowUntrustedPreviews"`,
		},
		"another input":         {unitBlock("with: { token: a, units: { core: " + goodRead + " } }"), `the key "token"`},
		"no with":               {unitBlock("timeout: 15s"), "providers.net.with must be a map"},
		"with is an expression": {unitBlock(`with: "${ values.a }"`), "providers.net.with must be a map"},
		"no units":              {unitBlock("with: {}"), "with.units must be a map"},
		"units is an expression": {
			unitsOf(`"${ values.a }"`), "with.units must be a map",
		},
		"units is a list": {unitsOf("[" + goodRead + "]"), "with.units must be a map"},
		"an empty map":    {unitsOf("{}"), "has 0 stacks"},
		"too many units":  {unitsOf(manyUnits(21)), "has 21 stacks"},
		"an empty key":    {unitsOf(`{ "": ` + goodRead + " }"), "the key"},
		"a digit first":   {unitsOf("{ 1a: " + goodRead + " }"), "the key"},
		"a dot in a key":  {unitsOf("{ a.b: " + goodRead + " }"), "the key"},
		"a line end":      {unitsOf(`{ "a\n": ` + goodRead + " }"), "the key"},
		"a letter outside ASCII": {
			unitsOf("{ é: " + goodRead + " }"), "the key",
		},
		"a long key":      {unitsOf("{ " + strings.Repeat("k", 65) + ": " + goodRead + " }"), "the key"},
		"a unit as text":  {unitsOf("{ core: " + goodUnit + " }"), "units.core must be a map"},
		"no unit":         {unitsOf("{ core: { outputs: [a] } }"), "core.unit must be text"},
		"an empty unit":   {unitReadOf(`""`, "[a]"), "is not a stack or a workspace"},
		"a number":        {unitReadOf("7", "[a]"), "core.unit must be text"},
		"a list of units": {unitReadOf("["+goodUnit+"]", "[a]"), "core.unit must be text"},
		"an expression for the unit": {
			unitReadOf(`"opentofu:acme/${ values.a }"`, "[a]"), "core.unit must be plain text",
		},
		"a namespace":       {unitReadOf("acme", "[a]"), "is not a stack or a workspace"},
		"a collection":      {unitReadOf("acme/network", "[a]"), "is not a stack or a workspace"},
		"the server":        {unitReadOf(`"*"`, "[a]"), "is not a stack or a workspace"},
		"no name":           {unitReadOf(`"opentofu:acme/"`, "[a]"), "is not a stack or a workspace"},
		"no tool":           {unitReadOf(`":acme/network"`, "[a]"), "is not a stack or a workspace"},
		"another namespace": {unitReadOf(`"opentofu:other/network"`, "[a]"), "is not in the namespace acme"},
		"another case":      {unitReadOf(`"opentofu:Acme/network"`, "[a]"), "core.unit"},

		"a long text for the unit": {
			unitReadOf(strings.Repeat("u", 1000), "[a]"), "(cut, 1000 characters) is not a stack",
		},
		"a long unit of another namespace": {
			unitReadOf(`"opentofu:other/`+strings.Repeat("u", 200)+`"`, "[a]"), "(cut, 215 characters) is not in the",
		},
		"a long key of a unit": {
			unitsOf("{ " + strings.Repeat("k", 1000) + ": " + goodRead + " }"), "(cut, 1000 characters) must have",
		},
		"a long key of the block": {
			unitBlock(strings.Repeat("k", 1000) + ": a"), "(cut, 1000 characters) is not allowed",
		},
		"a line end in the name of the block": {
			"schemaVersion: 1\nproviders:\n  \"a\\n\\u202e\": { use: outputs/opendustpan }\n",
			`providers."a\n\u202e".with must be a map`,
		},

		"no outputs":                  {unitsOf("{ core: { unit: " + goodUnit + " } }"), "core.outputs must be a list"},
		"outputs is text":             {unitReadOf(goodUnit, "vpc_id"), "core.outputs must be a list"},
		"an empty list":               {unitReadOf(goodUnit, "[]"), "has 0 names"},
		"too many names":              {unitReadOf(goodUnit, manyNames(101)), "has 101 names"},
		"an empty name":               {unitReadOf(goodUnit, `[""]`), "outputs[0] has 0 bytes"},
		"a long name":                 {unitReadOf(goodUnit, "[a, "+strings.Repeat("n", 257)+"]"), "outputs[1] has 257 bytes"},
		"a name two times":            {unitReadOf(goodUnit, "[a, b, a]"), `the name "a" two times`},
		"a name in two styles":        {unitReadOf(goodUnit, `[a, "\x61"]`), `the name "a" two times`},
		"a number as a name":          {unitReadOf(goodUnit, "[1]"), "outputs[0] must be text"},
		"a map as a name":             {unitReadOf(goodUnit, "[{ a: b }]"), "outputs[0] must be text"},
		"a list with the tag of text": {unitReadOf(goodUnit, "[!!str [a]]"), "outputs[0] must be text"},
		"a tag on a name":             {unitReadOf(goodUnit, "[!x a]"), "outputs[0] must be text"},
		"an expression as a name": {
			unitReadOf(goodUnit, `["${ values.a }"]`), "outputs[0] must be plain text",
		},
		"a control character": {unitReadOf(goodUnit, `["a\nb"]`), "control character"},
		"a hidden character":  {unitReadOf(goodUnit, `["a\u202eb"]`), "hidden character"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.m.newUnit(t, "acme", "opentofu", "network")
			f.m.newUnit(t, "acme", "pulumi", "app/dev")

			for i := range 20 {
				f.m.newUnit(t, "acme", "opentofu", fmt.Sprintf("w%d", i))
			}

			_, _, err := f.svc.Create(t.Context(), actor("admin"), f.ns, newProfileInput("units", tc.doc, ""))
			checkUnitOutputsError(t, "create", err, tc.want)

			p := f.create(t)
			_, _, err = f.svc.Save(t.Context(), actor("admin"), f.target(profile.RefByID(p.ID)),
				profile.Change{Base: 1, Document: []byte(tc.doc), Reason: ""})
			checkUnitOutputsError(t, "save", err, tc.want)
		})
	}
}

func checkUnitOutputsError(t *testing.T, call string, err error, want string) {
	t.Helper()

	if want == "" {
		if err != nil {
			t.Errorf("%s: error = %v, want none", call, err)
		}

		return
	}

	if !errors.Is(err, profile.ErrInvalid) || !strings.Contains(err.Error(), want) {
		t.Errorf("%s: error = %v, want ErrInvalid with %q", call, err, want)
	}
}
