package launcher_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
)

// oneVariable checks one variable x with the value.
func oneVariable(value string) (*launcher.RunVariables, error) {
	return launcher.NewRunVariables([]launcher.RunVariable{{Name: "x", Value: value}})
}

// TestRunVariablesHoldTheSecretTexts proves the texts to mask of each form that
// the OpenTofu CLI writes, and the file with the expression as it came.
func TestRunVariablesHoldTheSecretTexts(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		value string
		want  []string
	}{
		"string":       {`"s3cr3t"`, []string{`"s3cr3t"`, "s3cr3t"}},
		"empty string": {`""`, nil},
		"escapes": {
			`"a\nbcde\"f\\"`,
			[]string{
				`"a\nbcde\"f\\"`, "a\nbcde\"f\\", `a\nbcde\"f\\`, `bcde"f\`, `a\\nbcde\\\"f\\\\`,
			},
		},
		"code points": {`"\u200b\U000e0001z"`, []string{
			`"\u200b\U000e0001z"`, "\u200b\U000e0001z", `\u200b\U000e0001z`, `\\u200b\\U000e0001z`,
		}},
		"template sign": {`"$${a} %%{b} $$${c}"`, []string{
			`"$${a} %%{b} $$${c}"`, "${a} %{b} $${c}", `$${a} %%{b} $$${c}`,
		}},
		"template sign and quote": {`"abc<\"$${x"`, []string{
			`"abc<\"$${x"`, `abc<\"$${x`, `abc<"${x`, `abc<\"${x`, `abc\u003c\"${x`, `abc<\\\"${x`,
			`abc<\\\"$${x`,
		}},
		"JSON escapes": {`"abc<&>"`, []string{`"abc<&>"`, "abc<&>", `abc\u003c\u0026\u003e`}},
		"lines": {`"key: |\n    line1\r\n  ab\n"`, []string{
			`"key: |\n    line1\r\n  ab\n"`, `key: |\n    line1\r\n  ab\n`, "key: |\n    line1\r\n  ab\n",
			`key: |\\n    line1\\r\\n  ab\\n`, "key: |", "line1",
		}},
		"JSON": {`"{\"id\":[\"leaf1\",7],\"a b c\":\"l1xx\\nl2yy\"}"`, []string{
			`"{\"id\":[\"leaf1\",7],\"a b c\":\"l1xx\\nl2yy\"}"`,
			`{\"id\":[\"leaf1\",7],\"a b c\":\"l1xx\\nl2yy\"}`,
			`{"id":["leaf1",7],"a b c":"l1xx\nl2yy"}`,
			`{\\\"id\\\":[\\\"leaf1\\\",7],\\\"a b c\\\":\\\"l1xx\\\\nl2yy\\\"}`,
			"leaf1", "a b c", "l1xx\nl2yy", `l1xx\nl2yy`, `l1xx\\nl2yy`, "l1xx", "l2yy",
		}},
		"JSON with text after it": {`"{\"k\":\"leaf1\",\"n\":1e999} [\"leaf2\"] x"`, []string{
			`"{\"k\":\"leaf1\",\"n\":1e999} [\"leaf2\"] x"`, `{\"k\":\"leaf1\",\"n\":1e999} [\"leaf2\"] x`,
			`{"k":"leaf1","n":1e999} ["leaf2"] x`, `{\\\"k\\\":\\\"leaf1\\\",\\\"n\\\":1e999} [\\\"leaf2\\\"] x`,
			"leaf1", "leaf2",
		}},
		"list": {`["one1", 2, ["two2"]]`, []string{`["one1", 2, ["two2"]]`, "one1", "two2"}},
		"object": {
			"{\n  key    = \"val1\"\n  \"a b c\" = { n = null }\n}",
			[]string{"{\n  key    = \"val1\"\n  \"a b c\" = { n = null }\n}", "val1", "a b c"},
		},
		"number":  {"-1.5e+3", nil},
		"boolean": {"true", nil},
		"null":    {"null", nil},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := oneVariable(tc.value)
			if err != nil {
				t.Fatalf("NewRunVariables: %v", err)
			}

			want := slices.Sorted(slices.Values(tc.want))
			if !slices.Equal(got.Texts(), want) {
				t.Errorf("texts = %q, want %q", got.Texts(), want)
			}

			if file := string(got.File()); file != "x = "+tc.value+"\n" {
				t.Errorf("file = %q, want the value as it came", file)
			}
		})
	}
}

// TestRunVariablesRefuseAHostileValue sends each value that is not in the form
// of the CLI. A value that passed could add a second variable to the file, run a
// function, or hold a text that the masks do not know. The error never shows a
// value.
//
// Removal test: remove a rule of the reader, and its row fails.
func TestRunVariablesRefuseAHostileValue(t *testing.T) {
	t.Parallel()

	for name, value := range map[string]string{
		"empty":                      "",
		"second variable":            "\"LEAK\"\ny = 1",
		"comment":                    "\"LEAK\" # c",
		"space before":               " \"LEAK\"",
		"new line after":             "\"LEAK\"\n",
		"function":                   `file("LEAK")`,
		"reference":                  "LEAK",
		"template":                   `"${file("LEAK")}"`,
		"directive":                  `"%{if true}LEAK%{endif}"`,
		"heredoc":                    "<<EOT\nLEAK\nEOT",
		"operator":                   `"LEAK" == "x"`,
		"no end of string":           `"LEAK`,
		"no end after an escape":     `"LEAK\"`,
		"no end of escape":           `"LEAK\`,
		"new line in a string":       "\"LEAK\n\"",
		"hidden character":           "\"LEAK\u200b\"",
		"unknown escape":             `"LEAK\x"`,
		"short escape":               `"LEAK\u12"`,
		"escape with a sign":         `"LEAK\u+123"`,
		"surrogate":                  `"LEAK\ud800"`,
		"escape above the last rune": `"LEAK\Uffffffff"`,
		"not UTF-8":                  "\"LEAK\xff\"",
		"not in the form NFC":        "\"LEAK e\u0301\"",
		"text above the mask limit":  `"LEAK` + strings.Repeat("<", launcher.MaxMaskLen/4) + `"`,
		"list with no comma":         `["LEAK" "x"]`,
		"list with no end":           `["LEAK",`,
		"object with no equals":      `{LEAK "x"}`,
		"object with no separator":   `{a = "LEAK" b = "x"}`,
		"object with no end":         `{a = "LEAK"`,
		"object key from a function": `{(file("LEAK")) = 1}`,
		"too deep":                   strings.Repeat("[", 100) + `"LEAK"` + strings.Repeat("]", 100),
		"word after a number":        "1LEAK",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := oneVariable(value)
			if !errors.Is(err, launcher.ErrRunVariable) || got != nil {
				t.Fatalf("NewRunVariables = %v, %v, want ErrRunVariable", got, err)
			}

			if strings.Contains(err.Error(), "LEAK") {
				t.Errorf("the error %q shows the value", err)
			}
		})
	}
}

// TestRunVariablesRefuseAHostileName sends names that would change the file.
//
// Removal test: remove the check of the name or of the second name.
func TestRunVariablesRefuseAHostileName(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"", "a b", "a\nb", "a=1", "1a", "-a", "a.b", "a\"", "a\u200b", "a#", "\xff", strings.Repeat("a", launcher.MaxRunVariableName+1)} {
		if _, err := launcher.NewRunVariables([]launcher.RunVariable{{Name: name, Value: "1"}}); !errors.Is(
			err, launcher.ErrRunVariable,
		) {
			t.Errorf("the name %q: %v, want ErrRunVariable", name, err)
		}
	}

	for _, name := range []string{"a", "_a", "a-1", "größe", "col·legi", strings.Repeat("a", launcher.MaxRunVariableName)} {
		if _, err := launcher.NewRunVariables([]launcher.RunVariable{{Name: name, Value: "1"}}); err != nil {
			t.Errorf("the name %q: %v, want no error", name, err)
		}
	}

	twice := []launcher.RunVariable{{Name: "a", Value: "1"}, {Name: "a", Value: "2"}}
	if _, err := launcher.NewRunVariables(twice); !errors.Is(err, launcher.ErrRunVariable) {
		t.Errorf("a name that is there twice: %v, want ErrRunVariable", err)
	}
}

// TestRunVariablesLeavePlaceForTheCredentials proves that the texts at their limit
// and the credentials of a step at theirs fit in one masker.
func TestRunVariablesLeavePlaceForTheCredentials(t *testing.T) {
	t.Parallel()

	// The tokens of the handoff, of the job and of git.
	const tokens = 3
	if launcher.MaxRunVariableTexts+launcher.MaxCredentialFiles+tokens > launcher.MaxMaskValues {
		t.Errorf("%d texts, %d files and %d tokens do not fit in %d values", launcher.MaxRunVariableTexts,
			launcher.MaxCredentialFiles, tokens, launcher.MaxMaskValues)
	}
}

// TestRunVariablesLimits proves both limits at the limit and one above it.
//
// Removal test: remove a limit.
func TestRunVariablesLimits(t *testing.T) {
	t.Parallel()

	// The file is `x = "aaa"` and a new line.
	const around = len("x = \"\"\n")

	atLimit := `"` + strings.Repeat("a", launcher.MaxRunVariablesFile-around) + `"`
	if _, err := oneVariable(atLimit); err != nil {
		t.Errorf("a file at the limit: %v", err)
	}

	if _, err := oneVariable(strings.Replace(atLimit, "a", "aa", 1)); !errors.Is(err, launcher.ErrRunVariable) {
		t.Errorf("a file above the limit: %v, want ErrRunVariable", err)
	}

	// Each string gives two texts: with its quotes and without them.
	vars := make([]launcher.RunVariable, 0, launcher.MaxRunVariableTexts)
	for i := range launcher.MaxRunVariableTexts / 2 {
		vars = append(vars, launcher.RunVariable{Name: fmt.Sprintf("v%d", i), Value: fmt.Sprintf(`"secret-%d"`, i)})
	}

	if _, err := launcher.NewRunVariables(vars); err != nil {
		t.Errorf("%d texts: %v", launcher.MaxRunVariableTexts, err)
	}

	vars = append(vars, launcher.RunVariable{Name: "last", Value: `["secret"]`})
	if _, err := launcher.NewRunVariables(vars); !errors.Is(err, launcher.ErrRunVariable) {
		t.Errorf("%d texts: %v, want ErrRunVariable", launcher.MaxRunVariableTexts+2, err)
	}
}
