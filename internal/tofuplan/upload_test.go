package tofuplan_test

import (
	"bytes"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/tofuplan"
)

const displayStart = `{"format_version":"1.2","terraform_version":"1.12.12","planned_values":{},`

func displayWith(value string) []byte {
	return []byte(displayStart + `"extra":` + value + "}")
}

func TestEqualUploadDisplays(t *testing.T) {
	t.Parallel()

	if !tofuplan.EqualUploadDisplays(realPlan, realPlan) {
		t.Fatal("the recorded OpenTofu render must compare equal")
	}

	for _, pair := range [][2]string{
		{`{"a":[null,false,"x"],"b":1}`, `{ "b":1.00, "\u0061":[null,false,"\u0078"] }`},
		{"-0.00", "0e10"},
		{"-123.450", "-0.012345E+4"},
		{"1000e999999990", "1e999999993"},
		{"9007199254740993", "90071992547409930e-1"},
	} {
		if !tofuplan.EqualUploadDisplays(displayWith(pair[0]), displayWith(pair[1])) {
			t.Errorf("%s and %s are the same value and differ", pair[0], pair[1])
		}
	}
}

func TestEqualUploadDisplaysMismatch(t *testing.T) {
	t.Parallel()

	for _, field := range []string{"timestamp", "configuration", "prior_state", "output_changes", "resource_changes"} {
		changed := bytes.Replace(realPlan, []byte(`"`+field+`"`), []byte(`"canary"`), 1)
		if tofuplan.EqualUploadDisplays(changed, realPlan) {
			t.Errorf("missed a change to %s", field)
		}
	}

	for _, pair := range [][2]string{
		{"9007199254740992", "9007199254740993"},
		{"1.00000000000000001", "1"},
		{"1e-999999999", "0"},
		{"1", "-1"},
		{"1", `"1"`},
		{"[1,2]", "[2,1]"},
		{`{"a":null}`, "{}"},
		{"[]", "null"},
		{"false", "true"},
		{`{"mode":"normal","actions":[]}`, `{"mode":"destroy","actions":[]}`},
	} {
		if tofuplan.EqualUploadDisplays(displayWith(pair[0]), displayWith(pair[1])) {
			t.Errorf("%s and %s differ and compare equal", pair[0], pair[1])
		}
	}
}

func TestEqualUploadDisplaysRefused(t *testing.T) {
	t.Parallel()

	for name, raw := range map[string][]byte{
		"missing":            nil,
		"hint only":          []byte(`{"mode":"normal","actions":[]}`),
		"unsupported tool":   bytes.Replace(realPlan, []byte("1.12.12"), []byte("1.12.13"), 1),
		"unsupported format": bytes.Replace(realPlan, []byte("1.2"), []byte("1.3"), 1),
		"missing values":     bytes.Replace(realPlan, []byte("planned_values"), []byte("canary"), 1),
		"duplicate":          []byte(displayStart + `"format_version":"1.2"}`),
		"nested duplicate":   displayWith(`[{"a":1,"\u0061":1}]`),
		"truncated":          displayWith("["),
		"trailing":           []byte(string(realPlan) + "{}"),
		"trailing letter":    []byte(string(realPlan) + "x"),
		"trailing bracket":   []byte(string(realPlan) + "}"),
		"trailing zero byte": []byte(string(realPlan) + "\x00"),
		"null values":        []byte(`{"format_version":"1.2","terraform_version":"1.12.12","planned_values":null}`),
		"invalid UTF-8":      displayWith("\"\xff\""),
		"lone surrogate":     displayWith(`"\ud800"`),
		"exponent":           displayWith("1e2147483648"),
		"number":             displayWith(strings.Repeat("1", 1025)),
		"depth":              displayWith(strings.Repeat("[", 64) + strings.Repeat("]", 64)),
		"tokens":             displayWith("[" + strings.Repeat("0,", 500_000) + "0]"),
		"bytes":              displayWith(`"` + strings.Repeat("a", 8<<20) + `"`),
	} {
		if tofuplan.EqualUploadDisplays(raw, raw) || tofuplan.EqualUploadDisplays(raw, realPlan) ||
			tofuplan.EqualUploadDisplays(realPlan, raw) {
			t.Errorf("accepted %s", name)
		}
	}
}

// TestEqualUploadDisplaysAtLimits accepts the greatest value of each limit, and
// refuses one more.
func TestEqualUploadDisplaysAtLimits(t *testing.T) {
	t.Parallel()

	// Two delimiters of the document, four names, two versions, two delimiters
	// of the planned values and two of the array.
	const otherTokens = 12

	list := func(n int) []byte { return displayWith("[" + strings.Repeat("0,", n-1) + "0]") }
	nested := func(n int) []byte { return displayWith(strings.Repeat("[", n) + strings.Repeat("]", n)) }
	text := func(n int) []byte {
		return displayWith(`"` + strings.Repeat("a", n-len(displayWith(`""`))) + `"`)
	}

	for name, tc := range map[string]struct{ at, over []byte }{
		"bytes":    {text(8 << 20), text(8<<20 + 1)},
		"tokens":   {list(500_000 - otherTokens), list(500_000 - otherTokens + 1)},
		"depth":    {nested(63), nested(64)},
		"number":   {displayWith(strings.Repeat("1", 1024)), displayWith(strings.Repeat("1", 1025))},
		"exponent": {displayWith("1e2147483647"), displayWith("1e2147483648")},
		"negative": {displayWith("1e-2147483648"), displayWith("1e-2147483649")},
	} {
		if !tofuplan.EqualUploadDisplays(tc.at, tc.at) {
			t.Errorf("%s: refused the greatest value", name)
		}

		if tofuplan.EqualUploadDisplays(tc.over, tc.over) {
			t.Errorf("%s: accepted one more", name)
		}
	}
}
