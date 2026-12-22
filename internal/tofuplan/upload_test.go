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

func TestUploadMode(t *testing.T) {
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
			t.Error("equivalent JSON values differ")
		}
	}
}

func TestUploadModeMismatch(t *testing.T) {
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
			t.Error("different JSON values compare equal")
		}
	}
}

func TestUploadModeDenied(t *testing.T) {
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
		"invalid UTF-8":      displayWith("\"\xff\""),
		"lone surrogate":     displayWith(`"\ud800"`),
		"exponent":           displayWith("1e2147483648"),
		"number":             displayWith(strings.Repeat("1", 1025)),
		"depth":              displayWith(strings.Repeat("[", 64) + strings.Repeat("]", 64)),
		"tokens":             displayWith("[" + strings.Repeat("0,", 100_000) + "0]"),
		"bytes":              displayWith(`"` + strings.Repeat("a", 8<<20) + `"`),
	} {
		if tofuplan.EqualUploadDisplays(raw, raw) || tofuplan.EqualUploadDisplays(raw, realPlan) ||
			tofuplan.EqualUploadDisplays(realPlan, raw) {
			t.Errorf("accepted %s", name)
		}
	}
}
