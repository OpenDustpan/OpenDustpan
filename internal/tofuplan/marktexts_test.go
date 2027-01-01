package tofuplan_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/planread"
	"opendustpan.org/opendustpan/internal/plansummary"
	"opendustpan.org/opendustpan/internal/tofuplan"
)

// profileText is a secret that OpenTofu does not know, so it marks no value with it.
const profileText = "tr0ub4dor"

// marked returns plan after MarkTexts, with its summary as text.
func marked(t *testing.T, plan string, texts ...string) (string, plansummary.UnitSummary, string) {
	t.Helper()

	list := make([][]byte, len(texts))
	for i, text := range texts {
		list[i] = []byte(text)
	}

	out, err := tofuplan.MarkTexts(t.Context(), strings.NewReader(plan), list)
	if err != nil {
		t.Fatalf("MarkTexts: %v", err)
	}

	summary, shown := readPlan(t, string(out))

	return string(out), summary, shown
}

// TestMarkTextsHidesInTheSummary proves that the summary shows each place of the text
// before the marks, that it shows none after them, and that it still shows the change.
func TestMarkTextsHidesInTheSummary(t *testing.T) {
	t.Parallel()

	const update = `{"actions":["update"],"before":%s,"after":%s,"after_unknown":%s,` +
		`"before_sensitive":%s,"after_sensitive":%s}`

	for name, change := range map[string]string{
		"a value":          fmt.Sprintf(update, `{"a":"x"}`, `{"a":"tr0ub4dor"}`, `{}`, `{}`, `{}`),
		"the value before": fmt.Sprintf(update, `{"a":"tr0ub4dor"}`, `{"a":"x"}`, `{}`, `{}`, `{}`),
		"inside a text":    fmt.Sprintf(update, `{"a":"x"}`, `{"a":"db://u:tr0ub4dor@h"}`, `{}`, `{}`, `{}`),
		"an escaped text":  fmt.Sprintf(update, `{"a":"x"}`, `{"a":"tr\u0030ub4dor"}`, `{}`, `{}`, `{}`),
		"inside a map":     fmt.Sprintf(update, `{"m":{"k":"x"}}`, `{"m":{"k":"tr0ub4dor"}}`, `{}`, `{"m":{}}`, `{"m":{}}`),
		"inside a list": fmt.Sprintf(
			update, `{"l":["x","y"]}`, `{"l":["x","tr0ub4dor"]}`, `{}`, `{"l":[false,false]}`, `{"l":[false,false]}`,
		),
		"a map in a list": fmt.Sprintf(
			update, `{"l":[{"k":"x"}]}`, `{"l":[{"k":"tr0ub4dor"}]}`, `{}`, `{"l":[{}]}`, `{"l":[{}]}`,
		),
		"a key of a map": fmt.Sprintf(
			update, `{"m":{"k":"x"}}`, `{"m":{"tr0ub4dor":"x"}}`, `{}`, `{"m":{}}`, `{"m":{}}`,
		),
		"a key of an open value": fmt.Sprintf(
			update, `{"m":{"k":"x"}}`, `{"m":{}}`, `{"m":{"tr0ub4dor":true}}`, `{"m":{}}`, `{"m":{}}`,
		),
		"a key in an open item": fmt.Sprintf(
			update, `{"l":[{"k":"x"}]}`, `{"l":[{}]}`, `{"l":[{"tr0ub4dor":true}]}`, `{"l":[{}]}`, `{"l":[{}]}`,
		),
		"next to a mark": fmt.Sprintf(
			update, `{"a":"x","b":"1"}`, `{"a":"tr0ub4dor","b":"2"}`, `{}`, `{"b":true}`, `{"b":true}`,
		),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			plan := string(planWith(change))
			if _, shown := readPlan(t, plan); !strings.Contains(shown, profileText) {
				t.Fatalf("the summary hides the text with no mark, so the case proves nothing: %s", shown)
			}

			_, summary, shown := marked(t, plan, profileText)
			if strings.Contains(shown, profileText) {
				t.Errorf("the summary shows the text: %s", shown)
			}

			if len(summary.Changes) != 1 || len(summary.Changes[0].Values) == 0 {
				t.Errorf("the summary does not show that a value changes: %s", shown)
			}
		})
	}
}

// TestMarkTextsKeepsTheRest proves that a mark hides only the value with the text, and
// that a reveal shows this value.
func TestMarkTextsKeepsTheRest(t *testing.T) {
	t.Parallel()

	plan := string(planWith(`{"actions":["update"],"before":{"a":"x","b":"old"},` +
		`"after":{"a":"tr0ub4dor","b":"new"},"after_unknown":{},"before_sensitive":{},"after_sensitive":{}}`))

	out, _, shown := marked(t, plan, profileText)
	if !strings.Contains(shown, "old") || !strings.Contains(shown, "new") {
		t.Errorf("the summary hides a value with no text: %s", shown)
	}

	revealed, err := tofuplan.SummaryRevealer{}.Reveal(t.Context(), strings.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}

	found := false

	for _, v := range revealed.Changes[0].Values {
		found = found || strings.Contains(string(v.After.JSON()), profileText)
	}

	if !found {
		t.Error("the reveal does not show the marked value")
	}
}

// TestMarkTextsOfNumbersAndShortTexts proves that a number counts as its text, and that
// a text below the limit of the log marks nothing.
func TestMarkTextsOfNumbersAndShortTexts(t *testing.T) {
	t.Parallel()

	plan := string(planWith(`{"actions":["update"],"before":{"n":1,"s":"p"},"after":{"n":8675309,"s":"abc"},` +
		`"after_unknown":{},"before_sensitive":{},"after_sensitive":{}}`))

	_, _, shown := marked(t, plan, "8675309", "abc", "")
	if strings.Contains(shown, "8675309") || !strings.Contains(shown, "abc") {
		t.Errorf("summary = %s, want no 8675309, and abc", shown)
	}
}

// TestMarkTextsOfAnAttributeName proves that a text that is also the name of an attribute
// does not hide the whole resource.
func TestMarkTextsOfAnAttributeName(t *testing.T) {
	t.Parallel()

	plan := string(planWith(`{"actions":["update"],"before":{"user":"x"},"after":{"user":"y"},` +
		`"after_unknown":{},"before_sensitive":{},"after_sensitive":{}}`))

	if _, _, shown := marked(t, plan, "user"); !strings.Contains(shown, `"y"`) {
		t.Errorf("summary = %s, want the value y", shown)
	}
}

// TestMarkTextsInAnAddress proves that no address shows a text, also one that OpenTofu
// escapes in the key of the address. The keys are the ones that OpenTofu 1.12.12 writes.
func TestMarkTextsInAnAddress(t *testing.T) {
	t.Parallel()

	for text, key := range map[string]string{
		profileText:       profileText,
		"q\"uo\\te":       `q\"uo\\te`,
		"li\nne\r\tend":   `li\nne\r\tend`,
		"te${mp}l%{ate}$": `te$${mp}l%%{ate}$`,
		"be\all":          `be\u0007ll`,
		"z\u200bw":        `z\u200bw`,
		"\U000e0001tag":   `\U000e0001tag`,
	} {
		address, err := json.Marshal(`module.m["` + key + `"].r.a["` + key + `"]`)
		if err != nil {
			t.Fatal(err)
		}

		plan := fmt.Sprintf(`{"format_version":"1.2","planned_values":{},"resource_changes":[{"address":%s,`+
			`"previous_address":%s,"type":"r","change":{"actions":["create"],"before":null,"after":{},`+
			`"before_sensitive":false,"after_sensitive":{}}}]}`, address, address)

		_, summary, _ := marked(t, plan, text)

		const want = `module.m["[masked]"].r.a["[masked]"]`
		if got := summary.Changes[0]; got.Address != want || got.MovedFrom != want {
			t.Errorf("%q: address = %s, moved from %s, want %s", text, got.Address, got.MovedFrom, want)
		}
	}
}

// TestMarkTextsThatOverlapInAnAddress proves that no part of a text stays when two texts
// overlap in an address, in each order of the texts.
func TestMarkTextsThatOverlapInAnAddress(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ key, want string }{
		{"password123", "[masked]"}, {"password123-pass", "[masked]-[masked]"}, {"aaaaa", "[masked]"},
	} {
		change := `{"actions":["create"],"before":null,"after":{},"before_sensitive":false,"after_sensitive":{}}`
		plan := strings.ReplaceAll(string(planWith(change)), `"r.a"`, `"r.a[\"`+tc.key+`\"]"`)

		for _, texts := range [][]string{{"pass", "assword123", "aaaa"}, {"aaaa", "assword123", "pass"}} {
			_, summary, _ := marked(t, plan, texts...)
			if got, want := summary.Changes[0].Address, `r.a["`+tc.want+`"]`; got != want {
				t.Errorf("%s with %q: address = %s, want %s", tc.key, texts, got, want)
			}
		}
	}
}

// TestMarkTextsStaysReadable proves that no result is above a limit of the summary: the
// marks add bytes to the plan, and a mask can be longer than its text.
func TestMarkTextsStaysReadable(t *testing.T) {
	t.Parallel()

	const change = `{"actions":["create"],"before":null,"after":{"a":"tr0ub4dor"%s},"before_sensitive":false,"after_sensitive":{}}`

	filled := func(size int) string {
		return string(planWith(fmt.Sprintf(change, `,"b":"`+strings.Repeat("x", size)+`"`)))
	}

	// The plan fills the limit of the reader, so there is no place for a mark.
	large := filled(int(planread.MaxBytes) - len(filled(0)))
	address := strings.Replace(string(planWith(fmt.Sprintf(change, ""))), `"r.a"`,
		`"r.a.`+strings.Repeat("pass.", planread.MaxAddress/len("pass.")-1)+`"`, 1)

	for name, plan := range map[string]string{"a full plan": large, "a long address": address} {
		if _, err := (tofuplan.SummaryReader{}).Summarize(t.Context(), strings.NewReader(plan)); err != nil {
			t.Fatalf("%s: the summary with no marks = %v, so the case proves nothing", name, err)
		}

		out, err := tofuplan.MarkTexts(
			t.Context(),
			strings.NewReader(plan),
			[][]byte{[]byte(profileText), []byte("pass")},
		)
		if !errors.Is(err, plansummary.ErrPlanTooLarge) || out != nil {
			t.Errorf("%s: MarkTexts = %d bytes, %v, want ErrPlanTooLarge", name, len(out), err)
		}
	}
}

// TestDecodeRefusesAMaskedAddress proves that no graph takes a masked address for the
// address of a resource, also when only one address is masked. The summary still shows
// each resource when two have the same masked address.
func TestDecodeRefusesAMaskedAddress(t *testing.T) {
	t.Parallel()

	const resource = `{"address":"r.a[\"%s\"]","mode":"managed","type":"r","name":"a","index":"%s",` +
		`"provider_name":"registry.opentofu.org/a/r","change":{"actions":["create"],"before":null,"after":{},` +
		`"after_unknown":{},"before_sensitive":false,"after_sensitive":{}}}`

	plan := fmt.Sprintf(`{"format_version":"1.2","planned_values":{},"configuration":{"root_module":{"resources":[`+
		`{"address":"r.a","mode":"managed","type":"r","name":"a","provider_config_key":"r"}]}},"resource_changes":[%s,%s]}`,
		fmt.Sprintf(resource, "first-text", "first-text"), fmt.Sprintf(resource, "other-text", "other-text"))

	if _, err := tofuplan.Decode(strings.NewReader(plan), 0); err != nil {
		t.Fatalf("Decode with no mask = %v, so the case proves nothing", err)
	}

	_, summary, _ := marked(t, plan, "first-text", "other-text")
	if len(summary.Changes) != 2 {
		t.Errorf("the summary has %d changes, want 2", len(summary.Changes))
	}

	// With two equal addresses the graph has another reason to refuse.
	out, _, _ := marked(t, plan, "first-text")
	if _, err := tofuplan.Decode(strings.NewReader(out), 0); !errors.Is(err, tofuplan.ErrPlanFormat) {
		t.Errorf("Decode of one masked address = %v, want ErrPlanFormat", err)
	}
}

// TestMarkTextsOfTheOtherParts proves that the marks also reach the outputs and the
// drift. The summary shows no value of them, so the test reads the plan.
func TestMarkTextsOfTheOtherParts(t *testing.T) {
	t.Parallel()

	const change = `{"actions":["update"],"before":"x","after":%s,"before_sensitive":false,"after_sensitive":%s}`

	plan := fmt.Sprintf(`{"format_version":"1.2","planned_values":{},"output_changes":{"o":%s,"m":%s},`+
		`"resource_drift":[{"address":"r.a","type":"r","change":{"actions":["update"],"before":{},`+
		`"after":{"a":"tr0ub4dor"},"before_sensitive":{},"after_sensitive":{}}}]}`,
		fmt.Sprintf(change, `"tr0ub4dor"`, `false`), fmt.Sprintf(change, `{"tr0ub4dor":"x"}`, `{}`))

	out, _, _ := marked(t, plan, profileText)

	for part, want := range map[string]string{
		"the text of an output": `"o":{"actions":["update"],"after":"tr0ub4dor","after_sensitive":true`,
		"the key of an output":  `"m":{"actions":["update"],"after":{"tr0ub4dor":"x"},"after_sensitive":true`,
		"the drift":             `"after":{"a":"tr0ub4dor"},"after_sensitive":{"a":true}`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("%s has no mark: plan = %s, want %s", part, out, want)
		}
	}
}

// TestMarkTextsOfMarksWithAnotherShape proves that a value whose marks do not fit gets
// one mark for the whole value.
func TestMarkTextsOfMarksWithAnotherShape(t *testing.T) {
	t.Parallel()

	for name, marks := range map[string]string{
		"no marks": `null`, "a list for a map": `[]`, "false for a map": `false`, "a short list": `{"l":[]}`,
	} {
		plan := string(planWith(`{"actions":["create"],"before":null,"after":{"l":["x","tr0ub4dor"]},` +
			`"before_sensitive":false,"after_sensitive":` + marks + `}`))

		out, _, shown := marked(t, plan, profileText)
		if strings.Contains(shown, profileText) {
			t.Errorf("%s: the summary shows the text: %s", name, shown)
		}

		want := `"after_sensitive":true`
		if strings.HasPrefix(marks, "{") {
			want = `"after_sensitive":{"l":true}`
		}

		if !strings.Contains(out, want) {
			t.Errorf("%s: plan = %s, want %s", name, out, want)
		}
	}
}

// TestMarkTextsKeepsARealPlan proves that a plan with none of the texts has the same
// content after the call.
func TestMarkTextsKeepsARealPlan(t *testing.T) {
	t.Parallel()

	out, err := tofuplan.MarkTexts(t.Context(), bytes.NewReader(realPlan), [][]byte{[]byte("not in the plan")})
	if err != nil {
		t.Fatal(err)
	}

	var want, got bytes.Buffer
	if err := errors.Join(canonical(&want, realPlan), canonical(&got, out)); err != nil {
		t.Fatal(err)
	}

	if want.String() != got.String() {
		t.Error("the plan has another content")
	}
}

// canonical writes raw with sorted keys and with each number as its text.
func canonical(out *bytes.Buffer, raw []byte) error {
	var value any

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	if err := dec.Decode(&value); err != nil {
		return fmt.Errorf("decode: %w", err)
	}

	if err := json.NewEncoder(out).Encode(value); err != nil {
		return fmt.Errorf("encode: %w", err)
	}

	return nil
}

// TestMarkTextsRefuses proves that a plan that the reader cannot read completely gives
// an error with no part of the plan, and no output.
func TestMarkTextsRefuses(t *testing.T) {
	t.Parallel()

	for name, plan := range map[string]string{
		"no JSON":          `tr0ub4dor`,
		"a second key":     `{"format_version":"1.2","planned_values":{},"planned_values":{"tr0ub4dor":1}}`,
		"a failed plan":    `{"format_version":"1.2","planned_values":{},"errored":true}`,
		"a list as change": string(planWith(`["tr0ub4dor"]`)),
		"a null resource":  `{"format_version":"1.2","planned_values":{},"resource_changes":[null]}`,
		"a null drift":     `{"format_version":"1.2","planned_values":{},"resource_drift":[null]}`,
		"a null change":    string(planWith(`null`)),
		"a null output":    `{"format_version":"1.2","planned_values":{},"output_changes":{"o":null}}`,
		"no list":          `{"format_version":"1.2","planned_values":{},"resource_changes":"tr0ub4dor"}`,
		"no outputs map":   `{"format_version":"1.2","planned_values":{},"output_changes":["tr0ub4dor"]}`,
	} {
		out, err := tofuplan.MarkTexts(t.Context(), strings.NewReader(plan), [][]byte{[]byte(profileText)})
		if !errors.Is(err, plansummary.ErrPlanFormat) || out != nil || strings.Contains(fmt.Sprint(err), profileText) {
			t.Errorf("%s: MarkTexts = %d bytes, %v, want ErrPlanFormat with no text", name, len(out), err)
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := tofuplan.MarkTexts(ctx, bytes.NewReader(realPlan), [][]byte{[]byte(profileText)})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("MarkTexts with an ended context = %v, want context.Canceled", err)
	}
}
