package configedit_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/configedit"
)

func TestValues(t *testing.T) {
	t.Parallel()

	const pulumi = "config:\n  app:size: 3\n  app:name: \"3\"\n  app:on: true\n  app:none: null\n  app:hex: 0x10\n" +
		"  app:big: 12345678901234567890123\n  app:list: [1, a]\n  app:map: {b: 1}\n" +
		"  app:token:\n    secure: v1:canary\n  app:deep:\n    - a: {secure: v1:canary}\n"

	for _, tt := range []struct {
		name   string
		format configedit.Format
		doc    string
		key    string
		want   string
	}{
		{"a tofu text", configedit.FormatTofuVariables, `{"size": "s"}`, "size", `"s"`},
		{"a tofu object", configedit.FormatTofuVariables, `{"size": {"a": [1, 2.50]}}`, "size", `{"a":[1,2.50]}`},
		{"a very large tofu number", configedit.FormatTofuVariables, `{"size": 1e999}`, "size", "1e999"},
		{
			"one tofu key in two objects", configedit.FormatTofuVariables, `{"size": [{"a": 1}, {"a": {"a": 2}}]}`, "size",
			`[{"a":1},{"a":{"a":2}}]`,
		},
		{"a tofu null", configedit.FormatTofuVariables, `{"size": null}`, "size", "null"},
		{"no tofu key", configedit.FormatTofuVariables, `{}`, "size", "absent"},
		{"a number", configedit.FormatPulumiSettings, pulumi, "app:size", "3"},
		{"a text of digits", configedit.FormatPulumiSettings, pulumi, "app:name", `"3"`},
		{"a boolean", configedit.FormatPulumiSettings, pulumi, "app:on", "true"},
		{"a null", configedit.FormatPulumiSettings, pulumi, "app:none", "null"},
		{"a number that JSON has not", configedit.FormatPulumiSettings, pulumi, "app:hex", `"0x10"`},
		{"a long number", configedit.FormatPulumiSettings, pulumi, "app:big", "12345678901234567890123"},
		{"a list", configedit.FormatPulumiSettings, pulumi, "app:list", `[1,"a"]`},
		{"a mapping", configedit.FormatPulumiSettings, pulumi, "app:map", `{"b":1}`},
		{"an octal number", configedit.FormatPulumiSettings, "config:\n  a:b: 017\n", "a:b", `"017"`},
		{"a number with a separator", configedit.FormatPulumiSettings, "config:\n  a:b: 1_000\n", "a:b", `"1_000"`},
		{"an infinite number", configedit.FormatPulumiSettings, "config:\n  a:b: .inf\n", "a:b", `".inf"`},
		{
			"a hidden character", configedit.FormatPulumiSettings, "config:\n  a:b: \"x\\u202Ey\"\n", "a:b",
			`"x\u202ey"`,
		},
		{"a hidden character of tofu", configedit.FormatTofuVariables, "{\"size\": \"x\u200by\"}", "size", `"x\u200by"`},
		{
			"a hidden character above U+FFFF", configedit.FormatTofuVariables, "{\"size\": \"x\U000e0041\"}", "size",
			`"x\udb40\udc41"`,
		},
		{"no key", configedit.FormatPulumiSettings, pulumi, "app:gone", "absent"},
		{"an encrypted value", configedit.FormatPulumiSettings, pulumi, "app:token", "secret"},
		{"an encrypted value inside", configedit.FormatPulumiSettings, pulumi, "app:deep", "secret"},
	} {
		got, err := configedit.Values(tt.format, []byte(tt.doc), []string{tt.key})
		if err != nil {
			t.Errorf("%s: Values = %v", tt.name, err)

			continue
		}

		v, ok := got[tt.key]

		text := string(v.JSON)
		if v.Secret {
			text += "secret"
		}

		if !ok {
			text = "absent"
		}

		if text != tt.want {
			t.Errorf("%s: value = %s, want %s", tt.name, text, tt.want)
		}
	}
}

func TestValuesRefuses(t *testing.T) {
	t.Parallel()

	const canary = "canary"

	for name, tt := range map[string]struct {
		format configedit.Format
		doc    string
		key    string
		want   error
	}{
		"no format": {0, "{}", "size", configedit.ErrFile},
		"a bad key": {configedit.FormatTofuVariables, "{}", "a b", configedit.ErrInvalid},
		"no JSON":   {configedit.FormatTofuVariables, `{"size": ` + canary, "size", configedit.ErrFile},
		"an alias":  {configedit.FormatPulumiSettings, "config:\n  a:b: &x " + canary + "\n  a:c: *x\n", "a:c", configedit.ErrFile},
		"a key two times": {
			configedit.FormatPulumiSettings, "config:\n  a:b: " + canary + "\n  a:b: 2\n", "a:b", configedit.ErrFile,
		},
		"a nested key two times": {
			configedit.FormatPulumiSettings, "config:\n  a:b: {c: 1, c: " + canary + "}\n", "a:b", configedit.ErrFile,
		},
		"a nested key in two forms": {
			configedit.FormatPulumiSettings, "config:\n  a:b: [{\"\\u00e9\": 1, \"e\\u0301\": " + canary + "}]\n", "a:b",
			configedit.ErrFile,
		},
		"a nested key that is a list": {
			configedit.FormatPulumiSettings, "config:\n  a:b: {[" + canary + "]: 1}\n", "a:b", configedit.ErrFile,
		},
		"a nested tofu key two times": {
			configedit.FormatTofuVariables, `{"size": [{"canary": 1, "canary": 2}]}`, "size", configedit.ErrFile,
		},
		"a nested tofu key in two forms": {
			configedit.FormatTofuVariables, `{"size": {"\u00e9": 1, "e\u0301": 2}}`, "size", configedit.ErrFile,
		},
		"a hidden character in a tofu key": {configedit.FormatTofuVariables, "{}", "size\ufe0f", configedit.ErrInvalid},
		"a large file": {
			configedit.FormatTofuVariables, `{"size": "` + strings.Repeat("a", configedit.MaxFileBytes) + `"}`, "size",
			configedit.ErrFile,
		},
	} {
		_, err := configedit.Values(tt.format, []byte(tt.doc), []string{tt.key})
		if !errors.Is(err, tt.want) || strings.Contains(err.Error(), canary) {
			t.Errorf("%s: Values = %v, want %v and no value", name, err, tt.want)
		}
	}

	got, err := configedit.Values(configedit.FormatTofuVariables, nil, []string{"size"})
	if err != nil || len(got) != 0 {
		t.Errorf("Values of a missing file = %v, %v", got, err)
	}
}
