package configedit_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/configedit"
)

// TestEachReaderRefusesTheFile gives each hostile file to Apply, to Verify and
// to Changed. Each of the three reads the file alone, so none can rely on the
// check of another one.
func TestEachReaderRefusesTheFile(t *testing.T) {
	t.Parallel()

	const good = "config:\n  a:b: 1\n"

	for _, tc := range []struct {
		name   string
		format configedit.Format
		good   string
		doc    string
	}{
		{"tofu not UTF-8", tofu, `{}`, "{\"b\": \"\xff\"}"},
		{"tofu not JSON", tofu, `{}`, `{"b": 1,}`},
		{"tofu list", tofu, `{}`, `[1]`},
		{"tofu key twice", tofu, `{}`, `{"b": 1, "b": 1}`},
		{"tofu key in two Unicode forms", tofu, `{}`, "{\"\u00e9\": 1, \"e\u0301\": 1}"},
		{"tofu too large", tofu, `{}`, `{"b": "` + strings.Repeat("x", configedit.MaxFileBytes) + `"}`},
		{"no namespace", pulumi, good, "config:\n  b:\n    secure: x\n"},
		{"no namespace, number", pulumi, good, "config:\n  1: x\n"},
		{"merge key in the root", pulumi, good, "<<: {config: {\"a:b\": {secure: x}}}\nx: 1\n"},
		{"merge key in config", pulumi, good, "config:\n  <<: {\"a:b\": {secure: x}}\n  a:c: 1\n"},
		{"merge key in quotes", pulumi, good, "config:\n  a:c:\n    \"<<\": {x: 1}\n"},
		{"anchor", pulumi, good, "config:\n  a:c: &p 1\n"},
		{"tag", pulumi, good, "config:\n  a:c: !!str 1\n"},
		{"list", pulumi, good, "- 1\n"},
		{"text", pulumi, good, "x\n"},
		{"config is a list", pulumi, good, "config:\n  - 1\n"},
		{"config is text", pulumi, good, "config: x\n"},
		{"config twice", pulumi, good, "config:\n  a:c: 1\nconfig:\n  a:c: 1\n"},
		{"two documents", pulumi, good, "config:\n  a:c: 1\n---\nx: 1\n"},
		{"not UTF-8", pulumi, good, "config:\n  a:c: \xff\n"},
		{"next line character", pulumi, good, "config:\n  a:c: 1 # x\u0085\n"},
		{"line separator", pulumi, good, "config:\n  a:c: 1 # x\u2028\n"},
		{"paragraph separator", pulumi, good, "config:\n  a:c: 1 # x\u2029\n"},
		{"byte order mark", pulumi, good, "\ufeffconfig:\n  a:c: 1\n"},
		{"NUL", pulumi, good, "config:\n  a:c: 1 # \x00\n"},
		{"bare CR", pulumi, good, "config:\n  a:c: 1 # x\ry\n"},
		{"text starts with a line break", pulumi, good, "config:\n  a:c: \"\\nx\"\n"},
		{"text starts with a tab", pulumi, good, "config:\n  a:c: [\"\\tx\\ny\"]\n"},
		{"text starts with CR", pulumi, good, "config:\n  a:c: \"\\rx\\ny\"\n"},
		{"text starts with NEL", pulumi, good, "config:\n  a:c: \"\\Nx\\ny\"\n"},
		{"text starts with a line separator", pulumi, good, "config:\n  a:c: \"\\Lx\\ny\"\n"},
		{"text starts with a paragraph separator", pulumi, good, "x: \"\\Px\\ny\"\n"},
		{"secure behind a line break", pulumi, good, "config:\n  a:b:\n    \"\\nsecure\": v1\n"},
		{"edited key behind a line break", pulumi, good, "config:\n  \"\\na:b\":\n    secure: v1\n"},
		{"key with two lines", pulumi, good, "config:\n  a:c: {\"x\\ny\": 1}\n"},
		{"too large", pulumi, good, good + "# " + strings.Repeat("x", configedit.MaxFileBytes)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			key := map[configedit.Format]string{tofu: "a", pulumi: "a:b"}[tc.format]
			edit := set{key: `2`}.keys()

			out, applyErr := configedit.Apply(tc.format, []byte(tc.doc), edit)
			_, baseErr := configedit.Changed(tc.format, []byte(tc.doc), nil, []string{key})
			_, headErr := configedit.Changed(tc.format, nil, []byte(tc.doc), []string{key})

			for name, err := range map[string]error{
				"Apply":              applyErr,
				"Verify of the old":  configedit.Verify(tc.format, []byte(tc.doc), []byte(tc.good), edit),
				"Verify of the new":  configedit.Verify(tc.format, []byte(tc.good), []byte(tc.doc), edit),
				"Changed, the base":  baseErr,
				"Changed, the head ": headErr,
			} {
				if !errors.Is(err, configedit.ErrFile) || out != nil {
					t.Errorf("%s = %v, want ErrFile", name, err)
				}
			}
		})
	}
}

// TestApplyRefusesTheForm has files that the Pulumi CLI reads and whose lines
// the editor cannot tell for sure.
func TestApplyRefusesTheForm(t *testing.T) {
	t.Parallel()

	for name, doc := range map[string]string{
		"config section over lines":  "config:\n  {}\n",
		"comment in the config":      "config:\n  # c\n  {}\n",
		"two keys on one line":       "config: {\"a:b\": 1, \"a:c\": 2}\n",
		"key over lines":             "config:\n  ? a:b\n  : 1\n",
		"escaped key":                "config:\n  \"a\\x3ab\": 1\n",
		"root key in a flow mapping": "{x: 1}\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			out, err := configedit.Apply(pulumi, []byte(doc), set{"a:b": `2`}.keys())
			if !errors.Is(err, configedit.ErrFile) || out != nil {
				t.Fatalf("Apply = %q, %v, want ErrFile", out, err)
			}
		})
	}
}

// TestVerifyRefusesASecret shows that the last check alone keeps an encrypted
// value.
func TestVerifyRefusesASecret(t *testing.T) {
	t.Parallel()

	before := []byte("config:\n  a:b:\n    secure: x\n")

	for value, after := range map[string]string{`1`: "config:\n  a:b: 1\n", `null`: "config:\n"} {
		err := configedit.Verify(pulumi, before, []byte(after), set{"a:b": value}.keys())
		if !errors.Is(err, configedit.ErrSecret) {
			t.Errorf("Verify = %v, want ErrSecret", err)
		}
	}
}

func TestVerifyMissingFile(t *testing.T) {
	t.Parallel()

	for f, key := range map[configedit.Format]string{tofu: "a", pulumi: "a:b"} {
		if err := configedit.Verify(f, nil, nil, set{key: `null`}.keys()); err != nil {
			t.Errorf("Verify of a delete in a missing file = %v", err)
		}

		for _, value := range []string{`1`, `null`} {
			err := configedit.Verify(f, []byte("{}"), nil, set{key: value}.keys())
			if !errors.Is(
				err,
				configedit.ErrFile,
			) {
				t.Errorf("Verify of a removed file = %v, want ErrFile", err)
			}
		}
	}
}

func TestValueLimits(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		format configedit.Format
		value  string
		ok     bool
	}{
		{"exponent", tofu, `1e308`, true},
		{"large exponent", tofu, `1e309`, false},
		{"small exponent", tofu, `1E-309`, false},
		{"huge exponent", tofu, `1e999999999999999999999`, false},
		{"long number", tofu, strings.Repeat("1", 65), false},
		{"nested number", tofu, `{"x": [1e3000000]}`, false},
		{"one text in two Unicode forms", tofu, "{\"\u00e9\": 1, \"e\u0301\": 2}", false},
		{"int64", pulumi, `9223372036854775807`, true},
		{"short fraction", pulumi, `1.10`, true},
		{"exponent in YAML", pulumi, `1.5e3`, true},
		{"too many digits", pulumi, `12345678901234567890123`, false},
		{"rounded fraction", pulumi, `[9007199254740993.5]`, false},
		{"merge key", pulumi, `{"x": {"<<": {"y": 1}}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			key := map[configedit.Format]string{tofu: "a", pulumi: "a:b"}[tc.format]
			edit := set{key: tc.value}.keys()

			_, applyErr := configedit.Apply(tc.format, nil, edit)
			for _, err := range []error{configedit.Check(tc.format, edit), applyErr} {
				if tc.ok && err != nil || !tc.ok && !errors.Is(err, configedit.ErrInvalid) {
					t.Errorf("error = %v, want valid = %v", err, tc.ok)
				}
			}
		})
	}

	if err := configedit.Check(tofu, set{"e\u0301": `1`}.keys()); !errors.Is(err, configedit.ErrInvalid) {
		t.Errorf("Check of a key that is not in the normal form = %v, want ErrInvalid", err)
	}
}

// TestApplyKeepsTheRest has the cases where the lines of a value are hard to
// tell, and more than one edit of one file.
func TestApplyKeepsTheRest(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		format configedit.Format
		doc    string
		edit   set
		want   string
	}{
		{"comment in double quotes", pulumi, "config:\n  a:b: \"x\\\"\n    \n# y\"\n# z\n  a:c: 1\n", set{"a:b": `"n"`}, "config:\n  a:b: \"n\"\n# z\n  a:c: 1\n"},
		{"comment in single quotes", pulumi, "config:\n  a:b: 'é''\n# y'\n# z\n", set{"a:b": `"n"`}, "config:\n  a:b: \"n\"\n# z\n"},
		{"quotes on one line", pulumi, "config:\n  a:b: 'x' \n  # y'\n", set{"a:b": `"n"`}, "config:\n  a:b: \"n\"\n  # y'\n"},
		{"comment with no value", pulumi, "config:\n  a:b: # todo\n  a:c: 1\n", set{"a:b": `2`}, "config:\n  a:b: 2 # todo\n  a:c: 1\n"},
		{"deeper comments after the value", pulumi, "config:\n  a:b: 1 # keep\n\n    # a:c: 2\n    # a:d: 3\n\n  a:c: 1\n", set{"a:b": `3`}, "config:\n  a:b: 3 # keep\n\n    # a:c: 2\n    # a:d: 3\n\n  a:c: 1\n"},
		{"comment look-alike in a block", pulumi, "config:\n  a:b: |\n    x\n    # y\n  # z\n  a:c: 1\n", set{"a:b": `3`}, "config:\n  a:b: 3\n  # z\n  a:c: 1\n"},
		{"quoted key with no value", pulumi, "config:\n  a:b: {\"k # j\n    # z\"}\n  a:c: 1\n", set{"a:b": `3`}, "config:\n  a:b: 3\n  a:c: 1\n"},
		{"quoted key with no value in a list", pulumi, "config:\n  a:b: [? 'a\n    # b']\n  a:c: 1\n", set{"a:b": `null`}, "config:\n  a:c: 1\n"},
		{"comment look-alike before the last item", pulumi, "config:\n  a:b: [\"x\n    # y\", 1]\n  a:c: 1\n", set{"a:b": `3`}, "config:\n  a:b: 3\n  a:c: 1\n"},
		{"comment look-alike of a deleted key", pulumi, "config:\n  a:b: [\"x\n    # y\", 1]\n  a:c: 1\n", set{"a:b": `null`}, "config:\n  a:c: 1\n"},
		{"new key after a comment look-alike", pulumi, "config:\n  a:b: [\"x\n    # y\", 1]\n", set{"a:c": `2`}, "config:\n  a:b: [\"x\n    # y\", 1]\n  a:c: 2\n"},
		{"comment with no space before it", pulumi, "config:\n  a:d: 'k'# c\n", set{"a:d": `1`}, "config:\n  a:d: 1 # c\n"},
		{"text with more than one line", pulumi, "config:\n  a:b: 1\n", set{"a:b": `"x\n\ty\n"`}, "config:\n  a:b: \"x\\n\\ty\\n\"\n"},
		{"tab and one line", pulumi, "config:\n  a:b: 1\n", set{"a:b": `"\tx"`}, "config:\n  a:b: \"\\tx\"\n"},
		{"blank characters", pulumi, "config:\n  a:b: 1\n", set{"a:b": "\"\u2800\U0001d159\U00016fe4\U00013441\U00013442\""}, `config:` + "\n" + `  a:b: "\u2800\U0001d159\U00016fe4\U00013441\U00013442"` + "\n"},
		{"many edits", pulumi, "config:\n  a:a: 1\n  a:b: 1\n  a:c: 1\n  a:d: 1", set{"a:a": `null`, "a:b": `2`, "a:d": `3`, "a:e": `4`, "a:f": `5`}, "config:\n  a:b: 2\n  a:c: 1\n  a:d: 3\n  a:e: 4\n  a:f: 5\n"},
		{"delete the last and add", pulumi, "config:\n  a:a: 1\n# c\nz: 1\n", set{"a:a": `null`, "a:b": `2`}, "config:\n  a:b: 2\n# c\nz: 1\n"},
		{"tofu many edits", tofu, `{ "a": 1, "b": 1,  "c": 1, "d": 1 }`, set{"a": `null`, "b": `2`, "d": `null`, "e": `3`}, `{ "b": 2,  "c": 1,  "e": 3 }`},
		{"tofu replace each", tofu, `{"a": 1}`, set{"a": `null`, "b": `2`}, "{\n  \"b\": 2\n}"},
		{"tofu delete each", tofu, "{\n  \"a\": 1,\n  \"b\": 2\n}", set{"a": `null`, "b": `null`}, "{}"},
		{"tofu invisible characters", tofu, `{"a": 1}`, set{"a": "\"x\u3164\ufe0f\U000e0100\""}, `{"a": "x\u3164\ufe0f\udb40\udd00"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := configedit.Apply(tc.format, []byte(tc.doc), tc.edit.keys())
			if err != nil || string(got) != tc.want {
				t.Fatalf("Apply = %v\n%q\nwant\n%q", err, got, tc.want)
			}
		})
	}
}

// TestChangedReportsAnotherForm shows that a change of a value that keeps its
// meaning is still reported.
func TestChangedReportsAnotherForm(t *testing.T) {
	t.Parallel()

	got, err := configedit.Changed(
		tofu,
		[]byte(`{"a": 1.0, "b": 1}`),
		[]byte(`{"a": 1, "b": 1 }`),
		[]string{"b", "a", "a"},
	)
	if err != nil || !slices.Equal(got, []string{"a"}) {
		t.Fatalf("Changed = %v, %v, want a", got, err)
	}
}

// TestApplyRefusesATextThatTheCLIChanges gives values that the Pulumi CLI reads
// as other values after it writes the file again.
func TestApplyRefusesATextThatTheCLIChanges(t *testing.T) {
	t.Parallel()

	for _, value := range []string{
		`"\n"`, `"\nx"`, `"\tkey\nx"`, `"\rx\ny"`, `"\u0085x\ny"`, `"\u2028x\ny"`, `"\u2029x\ny"`,
		`["\nx"]`, `{"\nsecure": "x"}`, `{"a\nb": 1}`, `{"a": {"\n%": 1, "%": 2}}`,
	} {
		edit := set{"a:c": value}.keys()

		if err := configedit.Check(pulumi, edit); !errors.Is(err, configedit.ErrInvalid) {
			t.Errorf("Check of %s = %v, want ErrInvalid", value, err)
		}

		out, err := configedit.Apply(pulumi, []byte("config:\n  a:b: 1\n"), edit)
		if !errors.Is(err, configedit.ErrInvalid) || out != nil {
			t.Errorf("Apply of %s = %q, %v, want ErrInvalid", value, out, err)
		}
	}
}

// TestApplyBoundsTheSpace gives files with a large space before the last key,
// which each new key would repeat.
func TestApplyBoundsTheSpace(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		space int
		want  error
	}{{1024, nil}, {1025, configedit.ErrFile}, {configedit.MaxFileBytes - 100, configedit.ErrFile}} {
		space := strings.Repeat(" ", tc.space)

		_, err := configedit.Apply(tofu, []byte("{"+space+`"a": 1}`), set{"b": `2`}.keys())
		if !errors.Is(err, tc.want) {
			t.Errorf("tofu with %d spaces = %v, want %v", tc.space, err, tc.want)
		}

		doc := []byte("config:\n" + space + "a:a: 1\n")
		if _, err := configedit.Apply(pulumi, doc, set{"a:b": `2`}.keys()); !errors.Is(err, tc.want) {
			t.Errorf("Pulumi with %d spaces = %v, want %v", tc.space, err, tc.want)
		}
	}
}

// TestLimitOfTheKeys gives an edit with the most keys, and with one more.
func TestLimitOfTheKeys(t *testing.T) {
	t.Parallel()

	edit := set{}
	for i := range 256 {
		edit[fmt.Sprintf("k%d", i)] = `1`
	}

	if err := configedit.Check(tofu, edit.keys()); err != nil {
		t.Errorf("Check of 256 keys = %v", err)
	}

	edit["more"] = `1`
	if err := configedit.Check(tofu, edit.keys()); !errors.Is(err, configedit.ErrInvalid) {
		t.Errorf("Check of 257 keys = %v, want ErrInvalid", err)
	}
}

// TestErrorsAreShort gives files with long keys, which an error names.
func TestErrorsAreShort(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("\u00e9", 100_000)

	for name, err := range map[string]error{
		"tofu key twice": second(configedit.Apply(tofu, []byte(`{"`+long+`": 1, "`+long+`": 1}`), set{"a": `1`}.keys())),
		"Pulumi key twice": second(configedit.Changed(
			pulumi, []byte("config:\n  ? "+long+":a\n  : 1\n  ? "+long+":config:a\n  : 1\n"), nil, []string{"a:b"},
		)),
		"tofu key of the edit":   configedit.Check(tofu, set{long + " ": `1`}.keys()),
		"Pulumi key of the edit": configedit.Check(pulumi, set{long: `1`}.keys()),
		"no namespace":           second(configedit.Changed(pulumi, []byte("config:\n  ? "+long+"\n  : 1\n"), nil, []string{"a:b"})),
	} {
		if (!errors.Is(err, configedit.ErrFile) && !errors.Is(err, configedit.ErrInvalid)) || len(err.Error()) > 2000 {
			t.Errorf("%s: want an error with a short text, got %.300v", name, err)
		}
	}
}

func second[T any](_ T, err error) error { return err }

// TestApplyCost shows that the editor parses a file one time and not one time
// for each edit. A parse allocates memory for each entry of the file, so a
// parse for each edit multiplies the allocations by the number of edits.
//
// The test is not parallel: AllocsPerRun panics in a parallel test. The call
// to t.Setenv marks the test as serial.
func TestApplyCost(t *testing.T) {
	t.Setenv("CONFIGEDIT_SERIAL_TEST", "1")

	const entries, many = 5000, 256

	var members, lines strings.Builder

	for i := range entries {
		fmt.Fprintf(&members, `"m%d": [%d], `, i, i)
		fmt.Fprintf(&lines, "  a:m%d: [%d]\n", i, i)
	}

	for f, file := range map[configedit.Format]struct{ doc, key string }{
		tofu:   {"{" + members.String() + `"last": 1}`, "k"},
		pulumi: {"config:\n" + lines.String(), "a:k"},
	} {
		allocs := func(edits int) float64 {
			edit := set{}
			for i := range edits {
				edit[fmt.Sprintf("%s%d", file.key, i)] = `1`
			}

			keys := edit.keys()

			return testing.AllocsPerRun(1, func() {
				if _, err := configedit.Apply(f, []byte(file.doc), keys); err != nil {
					t.Errorf("Apply = %v", err)
				}
			})
		}

		one, all := allocs(1), allocs(many)
		if one < entries || all > 2*one {
			t.Errorf(
				"format %d: %d edits made %v allocations and one edit made %v, want less than twice",
				f,
				many,
				all,
				one,
			)
		}
	}
}
