package configedit_test

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/configedit"
)

const (
	tofu   = configedit.FormatTofuVariables
	pulumi = configedit.FormatPulumiSettings
)

// set is an edit in a test: a key and its JSON.
type set map[string]string

func (s set) keys() map[string][]byte {
	out := make(map[string][]byte, len(s))
	for k, v := range s {
		out[k] = []byte(v)
	}

	return out
}

func TestFormatOf(t *testing.T) {
	t.Parallel()

	for p, want := range map[string]configedit.Format{
		"prod.auto.tfvars.json": tofu, "env/prod.tfvars.json": tofu, "Pulumi.prod.yaml": pulumi, "a/Pulumi.a.b.yaml": pulumi,
		".tfvars.json": 0, "prod.tfvars": 0, "main.tf.json": 0, "Pulumi.yaml": 0, "Pulumi..yaml": 0, "pulumi.prod.yaml": 0,
		"Pulumi.prod.yml": 0, "Pulumi.prod.yaml/x": 0, "": 0,
	} {
		got, ok := configedit.FormatOf(p)
		if got != want || ok != (want != 0) {
			t.Errorf("FormatOf(%q) = %v, %v, want %v", p, got, ok, want)
		}
	}
}

func TestApply(t *testing.T) {
	t.Parallel()

	const stack = "# owner: core\nsecretsprovider: passphrase\nencryptionsalt: v1:abc\nconfig:\n" +
		"  # where\n  aws:region: us-east-1 # keep\n\n  # how big\n  \"app:size\": 'small'\n  app:tags:\n    a: b\n    # in\n    c: d\n" +
		"  # last\n  app:key:\n    secure: v1:zzz\n# end\n"

	for _, tc := range []struct {
		name   string
		format configedit.Format
		doc    string
		edit   set
		want   string
	}{
		{"tofu value", tofu, "{\n\t\"a\" : 1,\n\t\"size\":  \"s\" ,\n\t\"z\": [1,  2]\n}", set{"size": `"l"`}, "{\n\t\"a\" : 1,\n\t\"size\":  \"l\" ,\n\t\"z\": [1,  2]\n}"},
		{"tofu escaped key", tofu, `{"si\u007ae": 1, "b": "}\""}`, set{"size": `2`}, `{"si\u007ae": 2, "b": "}\""}`},
		{"tofu nested value", tofu, `{"a": {"b": [1, {"c": "]}"}]}, "d": 1}`, set{"a": `{"x":true}`}, `{"a": {"x": true}, "d": 1}`},
		{"tofu insert", tofu, "{\n  \"a\": 1,\n  \"b\": 2\n}\n", set{"c": `3`}, "{\n  \"a\": 1,\n  \"b\": 2,\n  \"c\": 3\n}\n"},
		{"tofu insert after one", tofu, "{\n    \"a\": 1\n}\n", set{"c": `3`}, "{\n    \"a\": 1,\n    \"c\": 3\n}\n"},
		{"tofu insert in empty", tofu, "{}", set{"c": `3`, "d": `4`}, "{\n  \"c\": 3,\n  \"d\": 4\n}"},
		{"tofu delete first", tofu, "{\n  \"a\": 1,\n  \"b\": 2\n}\n", set{"a": `null`}, "{\n  \"b\": 2\n}\n"},
		{"tofu delete last", tofu, "{\n  \"a\": 1,\n  \"b\": 2\n}\n", set{"b": `null`}, "{\n  \"a\": 1\n}\n"},
		{"tofu delete only", tofu, "{\n  \"a\": 1\n}\n", set{"a": `null`}, "{}\n"},
		{"tofu delete absent", tofu, `{"a": 1}`, set{"b": `null`}, `{"a": 1}`},
		{"tofu same value", tofu, `{"a": {"b":1}}`, set{"a": `{ "b" : 1 }`}, `{"a": {"b":1}}`},
		{"tofu big number", tofu, `{"a": 1}`, set{"a": `123456789012345678901234567890`}, `{"a": 123456789012345678901234567890}`},
		{"tofu direction mark", tofu, `{"a": 1}`, set{"a": "\"x\u202ey\U000e0001\""}, `{"a": "x\u202ey\udb40\udc01"}`},
		{"tofu template text", tofu, `{"a": 1}`, set{"a": `"${file(\"/x\")}"`}, `{"a": "${file(\"/x\")}"}`},
		{"pulumi plain value", pulumi, stack, set{"aws:region": `"eu-west-1"`}, strings.Replace(stack, "us-east-1", `"eu-west-1"`, 1)},
		{"pulumi quoted key", pulumi, stack, set{"app:size": `"large"`}, strings.Replace(stack, "'small'", `"large"`, 1)},
		{"pulumi block value", pulumi, stack, set{"app:tags": `{"a":"x"}`}, strings.Replace(stack, "\n    a: b\n    # in\n    c: d\n", " {\"a\": \"x\"}\n", 1)},
		{"pulumi insert", pulumi, stack, set{"app:new": `true`}, strings.Replace(stack, "v1:zzz\n", "v1:zzz\n  app:new: true\n", 1)},
		{"pulumi delete", pulumi, stack, set{"aws:region": `null`}, strings.Replace(stack, "  aws:region: us-east-1 # keep\n", "", 1)},
		{"pulumi same value", pulumi, stack, set{"aws:region": `"us-east-1"`}, stack},
		{"pulumi literal text", pulumi, "config:\n  a:b: |\n    x\n    # y\n\n  a:c: 1\n", set{"a:b": `"z"`}, "config:\n  a:b: \"z\"\n\n  a:c: 1\n"},
		{"pulumi folded lines", pulumi, "config:\n  a:b: one\n    two\n  a:c: 1", set{"a:b": `1`, "a:c": `2`}, "config:\n  a:b: 1\n  a:c: 2"},
		{"pulumi hash in text", pulumi, "config:\n  a:b: \"x # y\" # z\n", set{"a:b": `"q"`}, "config:\n  a:b: \"q\" # z\n"},
		{"pulumi flow value", pulumi, "config:\n  a:b: {\"x\": 1} # z\n", set{"a:b": `[1, "2"]`}, "config:\n  a:b: [1, \"2\"] # z\n"},
		{"pulumi CRLF", pulumi, "config:\r\n  a:b: 1 # z\r\n", set{"a:b": `2`, "a:c": `3`}, "config:\r\n  a:b: 2 # z\r\n  a:c: 3\r\n"},
		{"pulumi no last line end", pulumi, "config:\n  a:b: 1", set{"a:c": `3`}, "config:\n  a:b: 1\n  a:c: 3\n"},
		{"pulumi no config", pulumi, "encryptionsalt: x", set{"a:b": `1`}, "encryptionsalt: x\nconfig:\n  a:b: 1\n"},
		{"pulumi empty config", pulumi, "config: # c\nz: 1\n", set{"a:b": `1`}, "config: # c\n  a:b: 1\nz: 1\n"},
		{"pulumi empty flow config", pulumi, "config: {}\n", set{"a:b": `1`, "a:c": `2`}, "config:\n  a:b: 1\n  a:c: 2\n"},
		{"pulumi only comments", pulumi, "# note\n", set{"a:b": `1`}, "# note\nconfig:\n  a:b: 1\n"},
		{"pulumi long form", pulumi, "config:\n  aws:config:region: x\n", set{"aws:region": `"y"`}, "config:\n  aws:config:region: \"y\"\n"},
		{"pulumi words stay text", pulumi, "config:\n  a:b: 1\n", set{"a:b": `"yes"`}, "config:\n  a:b: \"yes\"\n"},
		{"pulumi line break in text", pulumi, "config:\n  a:b: 1\n", set{"a:b": `"x\n  a:c: 2\u2028\r"`}, "config:\n  a:b: \"x\\n  a:c: 2\\u2028\\u000d\"\n"},
		{"pulumi delete only", pulumi, "config:\n  a:b: 1\n", set{"a:b": `null`}, "config:\n"},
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

func TestApplyMakesAMissingFile(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		format configedit.Format
		edit   set
		want   string
	}{
		{tofu, set{"b": `2`, "a": `1`}, "{\n  \"a\": 1,\n  \"b\": 2\n}\n"},
		{pulumi, set{"a:c": `2`, "a:b": `1`}, "config:\n  a:b: 1\n  a:c: 2\n"},
	} {
		got, err := configedit.Apply(tc.format, nil, tc.edit.keys())
		if err != nil || string(got) != tc.want {
			t.Errorf("Apply = %q, %v, want %q", got, err, tc.want)
		}
	}

	for f, key := range map[configedit.Format]string{tofu: "a", pulumi: "a:b"} {
		got, err := configedit.Apply(f, nil, set{key: `null`}.keys())
		if err != nil || got != nil {
			t.Errorf("a delete in a missing file = %q, %v, want no file", got, err)
		}
	}
}

// TestApplyRefusesTheEdit sends each hostile edit to Check and to Apply, as if
// the other did not exist.
func TestApplyRefusesTheEdit(t *testing.T) {
	t.Parallel()

	const canary = "s3cr3t-canary"

	deep := strings.Repeat("[", 40) + strings.Repeat("]", 40)

	for _, tc := range []struct {
		name   string
		format configedit.Format
		edit   set
		want   error
	}{
		{"no key", tofu, set{}, configedit.ErrInvalid},
		{"unknown format", 0, set{"a": `1`}, configedit.ErrFile},
		{"tofu empty name", tofu, set{"": `1`}, configedit.ErrInvalid},
		{"tofu path", tofu, set{"a.b": `1`}, configedit.ErrInvalid},
		{"tofu comment name", tofu, set{"//": `1`}, configedit.ErrInvalid},
		{"tofu quote in name", tofu, set{`a": 1, "b`: `1`}, configedit.ErrInvalid},
		{"tofu name starts with digit", tofu, set{"1a": `1`}, configedit.ErrInvalid},
		{"tofu name not UTF-8", tofu, set{"a\xff": `1`}, configedit.ErrInvalid},
		{"pulumi no namespace", pulumi, set{"size": `1`}, configedit.ErrInvalid},
		{"pulumi long form", pulumi, set{"aws:config:region": `1`}, configedit.ErrInvalid},
		{"pulumi line break in name", pulumi, set{"a:b\n": `1`}, configedit.ErrInvalid},
		{"pulumi merge key", pulumi, set{"<<": `1`}, configedit.ErrInvalid},
		{"pulumi new line in name", pulumi, set{"a:b: 1\nencryptionsalt": `1`}, configedit.ErrInvalid},
		{"not JSON", tofu, set{"a": canary}, configedit.ErrInvalid},
		{"empty value", tofu, set{"a": ``}, configedit.ErrInvalid},
		{"two values", tofu, set{"a": `1, "b": 2`}, configedit.ErrInvalid},
		{"not UTF-8", tofu, set{"a": "\"\xff\""}, configedit.ErrInvalid},
		{"broken surrogate", tofu, set{"a": `"` + canary + `\ud800"`}, configedit.ErrInvalid},
		{"NUL", pulumi, set{"a:b": `"` + canary + `\u0000"`}, configedit.ErrInvalid},
		{"key twice in value", tofu, set{"a": `{"` + canary + `": 1, "` + canary + `": 2}`}, configedit.ErrInvalid},
		{"too deep", tofu, set{"a": deep}, configedit.ErrInvalid},
		{"new secure value", pulumi, set{"a:b": `{"secure": "` + canary + `"}`}, configedit.ErrSecret},
		{"new nested secure value", pulumi, set{"a:b": `[{"x": {"secure": "` + canary + `"}}]`}, configedit.ErrSecret},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, applyErr := configedit.Apply(tc.format, nil, tc.edit.keys())
			for _, err := range []error{configedit.Check(tc.format, tc.edit.keys()), applyErr} {
				if !errors.Is(err, tc.want) {
					t.Errorf("error = %v, want %v", err, tc.want)
				}

				if err != nil && strings.Contains(err.Error(), canary) {
					t.Errorf("the error holds the value: %v", err)
				}
			}
		})
	}
}

func TestApplyRefusesTheFile(t *testing.T) {
	t.Parallel()

	const canary = "s3cr3t-canary"

	for _, tc := range []struct {
		name   string
		format configedit.Format
		doc    string
		want   error
	}{
		{"tofu empty", tofu, "", configedit.ErrFile},
		{"tofu not JSON", tofu, `{"a": ` + canary + `}`, configedit.ErrFile},
		{"tofu array", tofu, `[{"a": 1}]`, configedit.ErrFile},
		{"tofu two objects", tofu, `{"a": 1}{"a": 2}`, configedit.ErrFile},
		{"tofu key twice", tofu, `{"a": 1, "\u0061": 2}`, configedit.ErrFile},
		{"tofu not UTF-8", tofu, "{\"a\": \"\xff\"}", configedit.ErrFile},
		{"tofu too large", tofu, `{"a": "` + strings.Repeat("x", configedit.MaxFileBytes) + `"}`, configedit.ErrFile},
		{"pulumi not YAML", pulumi, "config: [" + canary, configedit.ErrFile},
		{"pulumi list", pulumi, "- a\n", configedit.ErrFile},
		{"pulumi key twice", pulumi, "config:\n  a:b: 1\n  a:b: 2\n", configedit.ErrFile},
		{"pulumi key in both forms", pulumi, "config:\n  a:b: 1\n  a:config:b: 2\n", configedit.ErrFile},
		{"pulumi config twice", pulumi, "config:\n  a:b: 1\nconfig:\n  a:b: 2\n", configedit.ErrFile},
		{"pulumi flow config", pulumi, "config: {\"a:b\": 1}\n", configedit.ErrFile},
		{"pulumi flow root", pulumi, "{config: {\"a:b\": 1}}\n", configedit.ErrFile},
		{"pulumi config text", pulumi, "config: x\n", configedit.ErrFile},
		{"pulumi anchor", pulumi, "x: &p {a: 1}\nconfig:\n  a:b: 1\n", configedit.ErrFile},
		{"pulumi alias", pulumi, "config:\n  a:c: &p 1\n  a:b: *p\n", configedit.ErrFile},
		{"pulumi merge", pulumi, "x: &p {a:b: 1}\nconfig:\n  <<: *p\n", configedit.ErrFile},
		{"pulumi tag", pulumi, "config:\n  a:b: !!str 1\n", configedit.ErrFile},
		{"pulumi explicit key", pulumi, "config:\n  ? a:b\n  : 1\n", configedit.ErrFile},
		{"pulumi escaped key", pulumi, "config:\n  \"\\x61:b\": 1\n", configedit.ErrFile},
		{"pulumi two documents", pulumi, "config:\n  a:b: 1\n---\nconfig:\n  a:b: 2\n", configedit.ErrFile},
		{"pulumi config in the mark line", pulumi, "--- {config: {\"a:b\": 1}}\n", configedit.ErrFile},
		{"pulumi unusual line break", pulumi, "config:\n  a:c: 1 # x\u2028  a:b: 1\n", configedit.ErrFile},
		{"pulumi bare CR", pulumi, "config:\r  a:b: 1\r", configedit.ErrFile},
		{"pulumi byte order mark", pulumi, "\ufeffconfig:\n  a:b: 1\n", configedit.ErrFile},
		{"pulumi secure value", pulumi, "config:\n  a:b:\n    secure: " + canary + "\n", configedit.ErrSecret},
		{"pulumi nested secure value", pulumi, "config:\n  a:b:\n    - x: {secure: " + canary + "}\n", configedit.ErrSecret},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			key := map[configedit.Format]string{tofu: "a", pulumi: "a:b"}[tc.format]

			got, err := configedit.Apply(tc.format, []byte(tc.doc), set{key: `"new"`}.keys())
			if !errors.Is(err, tc.want) || got != nil {
				t.Fatalf("Apply = %q, %v, want %v", got, err, tc.want)
			}

			if strings.Contains(err.Error(), canary) {
				t.Errorf("the error holds text of the file: %v", err)
			}
		})
	}
}

// TestApplyRefusesToDeleteASecret shows that the delete of an encrypted value
// is refused too.
func TestApplyRefusesToDeleteASecret(t *testing.T) {
	t.Parallel()

	_, err := configedit.Apply(pulumi, []byte("config:\n  a:b:\n    secure: x\n"), set{"a:b": `null`}.keys())
	if !errors.Is(err, configedit.ErrSecret) {
		t.Fatalf("Apply = %v, want ErrSecret", err)
	}
}

func TestChanged(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		format     configedit.Format
		base, head []byte
		keys, want []string
	}{
		{"tofu format only", tofu, []byte(`{"a": {"b":1}}`), []byte("{\"x\": 1,\n \"a\": { \"b\": 1 } }"), []string{"a"}, nil},
		{"tofu value", tofu, []byte(`{"a": 1, "b": 1, "c": 1}`), []byte(`{"a": 2, "b": 1, "c": 2}`), []string{"b", "a"}, []string{"a"}},
		{"tofu new file", tofu, nil, []byte(`{"a": 1}`), []string{"a", "b"}, []string{"a"}},
		{"tofu file is gone", tofu, []byte(`{"a": 1}`), nil, []string{"a"}, []string{"a"}},
		{"pulumi format only", pulumi, []byte("config:\n  a:b: x\n"), []byte("config: {'a:b': \"x\"} # c\n"), []string{"a:b"}, nil},
		{"pulumi type", pulumi, []byte("config:\n  a:b: 1\n"), []byte("config:\n  a:b: '1'\n"), []string{"a:b"}, []string{"a:b"}},
		{"pulumi became secure", pulumi, []byte("config:\n  a:b: x\n"), []byte("config:\n  a:b:\n    secure: x\n"), []string{"a:b"}, []string{"a:b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := configedit.Changed(tc.format, tc.base, tc.head, tc.keys)
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("Changed = %v, %v, want %v", got, err, tc.want)
			}
		})
	}

	for f, doc := range map[configedit.Format]string{tofu: `{"a":1,"a":2}`, pulumi: "config:\n  a:b: 1\n  a:config:b: 2\n"} {
		key := map[configedit.Format]string{tofu: "a", pulumi: "a:b"}[f]
		if _, err := configedit.Changed(f, nil, []byte(doc), []string{key}); !errors.Is(err, configedit.ErrFile) {
			t.Errorf("Changed with a key twice = %v, want ErrFile", err)
		}
	}
}

// fuzzApply checks the promise of the package on any file: the edit is
// refused, or a second edit with the same values changes nothing and the file
// goes back to the same data for each key that the edit does not name.
func fuzzApply(f *testing.F, format configedit.Format, key, other string) {
	f.Helper()
	f.Fuzz(func(t *testing.T, doc, value string) {
		edit := set{key: value}.keys()

		out, err := configedit.Apply(format, []byte(doc), edit)
		if err != nil {
			if out != nil {
				t.Fatalf("a refused edit gave %q", out)
			}

			return
		}

		again, err := configedit.Apply(format, out, edit)
		if err != nil || !bytes.Equal(again, out) {
			t.Fatalf("the second edit gave %q, %v, want %q", again, err, out)
		}

		changed, err := configedit.Changed(format, []byte(doc), out, []string{other})
		if err != nil || len(changed) > 0 {
			t.Fatalf("the edit changed %v, %v: %q to %q", changed, err, doc, out)
		}
	})
}

func FuzzApplyTofu(f *testing.F) {
	f.Add("{\n  \"a\": 1,\n  \"b\": [\"x\", {\"y\": null}]\n}\n", `{"k": ["v", 1.5e3, true]}`)
	f.Add(`{"b":"\"}"}`, `null`)
	fuzzApply(f, configedit.FormatTofuVariables, "a", "b")
}

func FuzzApplyPulumi(f *testing.F) {
	f.Add(
		"x: 1\nconfig:\n  # c\n  a:a: v # d\n  a:b: |\n    x\n    # y\n\n  a:c:\n    - 1\n",
		`{"k": ["v", 1.5e3, true]}`,
	)
	f.Add("config: {}\n", `"\u2028\n"`)
	f.Add("config:\n  a:b: 1", `null`)
	fuzzApply(f, configedit.FormatPulumiSettings, "a:a", "a:b")
}

// TestVerifyRefusesAWrongResult gives the last check the result of a broken
// editor, as if the positions of the editor were wrong.
func TestVerifyRefusesAWrongResult(t *testing.T) {
	t.Parallel()

	const stack = "x: 1\nconfig:\n  a:b: 1\n  a:c: 1\n"

	for _, tc := range []struct {
		name          string
		format        configedit.Format
		before, after string
		edit          set
	}{
		{"tofu other key", tofu, `{"a": 1, "b": 1}`, `{"a": 2, "b": 2}`, set{"a": `2`}},
		{"tofu key is gone", tofu, `{"a": 1, "b": 1}`, `{"a": 2}`, set{"a": `2`}},
		{"tofu wrong value", tofu, `{"a": 1}`, `{"a": 3}`, set{"a": `2`}},
		{"tofu not deleted", tofu, `{"a": 1}`, `{"a": 1}`, set{"a": `null`}},
		{"tofu key twice", tofu, `{"a": 1}`, `{"a": 2, "a": 2}`, set{"a": `2`}},
		{"pulumi other key", pulumi, stack, "x: 1\nconfig:\n  a:b: 2\n  a:c: 2\n", set{"a:b": `2`}},
		{"pulumi other section", pulumi, stack, "x: 2\nconfig:\n  a:b: 2\n  a:c: 1\n", set{"a:b": `2`}},
		{"pulumi new section", pulumi, stack, "x: 1\ny: 1\nconfig:\n  a:b: 2\n  a:c: 1\n", set{"a:b": `2`}},
		{"pulumi type", pulumi, stack, "x: 1\nconfig:\n  a:b: 2\n  a:c: 1\n", set{"a:b": `"2"`}},
		{"pulumi not deleted", pulumi, stack, stack, set{"a:b": `null`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := configedit.Verify(tc.format, []byte(tc.before), []byte(tc.after), tc.edit.keys())
			if !errors.Is(err, configedit.ErrFile) {
				t.Fatalf("Verify = %v, want ErrFile", err)
			}
		})
	}
}
