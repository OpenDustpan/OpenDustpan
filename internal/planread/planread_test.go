package planread_test

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"opendustpan.org/opendustpan/internal/planread"
	"opendustpan.org/opendustpan/internal/plansummary"
)

var errDisplay = errors.New("the part changed")

func TestOpenRefuses(t *testing.T) {
	t.Parallel()

	const secret = "hunter-two"

	cases := []struct {
		name  string
		body  io.Reader
		limit int64
		want  error
	}{
		{"an empty document", strings.NewReader(""), 0, plansummary.ErrPlanFormat},
		{"a list", strings.NewReader(`["` + secret + `"]`), 0, plansummary.ErrPlanFormat},
		{"cut text", strings.NewReader(`{"a":"` + secret), 0, plansummary.ErrPlanFormat},
		{"two documents", strings.NewReader(`{"a":"` + secret + `"}{}`), 0, plansummary.ErrPlanFormat},
		{
			"a repeated key",
			strings.NewReader(`{"a":{"` + secret + `":1,"` + secret + `":2}}`),
			0,
			plansummary.ErrPlanFormat,
		},
		{"bad UTF-8", strings.NewReader("{\"a\":\"" + secret + "\xff\"}"), 0, plansummary.ErrPlanFormat},
		{"one byte above the limit", strings.NewReader(`{"a":"b"}`), 8, plansummary.ErrPlanTooLarge},
		{
			"too many levels",
			strings.NewReader(`{"a":` + strings.Repeat("[", 100) + strings.Repeat("]", 100) + `}`),
			0,
			plansummary.ErrPlanTooLarge,
		},
		{
			"too many fields", strings.NewReader(`{"a":1` + strings.Repeat(`,"a":1`, 1000) + `}`), 0,
			plansummary.ErrPlanTooLarge,
		},
		{
			"too many values", strings.NewReader(`{"a":[1` + strings.Repeat(`,1`, 5_000_000) + `]}`), 0,
			plansummary.ErrPlanTooLarge,
		},
		{"a changed part", io.MultiReader(strings.NewReader(`{"a":1}`), iotest.ErrReader(errDisplay)), 0, errDisplay},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			doc, err := planread.Open(tc.body, tc.limit)
			if !errors.Is(err, tc.want) || doc != nil {
				t.Fatalf("Open = %v, %v; want no document and %v", doc, err, tc.want)
			}

			if strings.Contains(err.Error(), secret) {
				t.Errorf("the error holds a part of the plan: %v", err)
			}
		})
	}
}

func TestOpenAtTheLimit(t *testing.T) {
	t.Parallel()

	doc, err := planread.Open(strings.NewReader(`{"a":"b"}`), 9)
	if err != nil || string(doc["a"]) != `"b"` {
		t.Errorf("Open = %v, %v; want the document", doc, err)
	}
}

func TestEachStopsAtTheLimit(t *testing.T) {
	t.Parallel()

	visited := 0
	visit := func(json.RawMessage) error {
		visited++

		return nil
	}

	if n, err := planread.Each(json.RawMessage(`[1,2]`), 2, "the list", visit); n != 2 || err != nil {
		t.Errorf("Each of 2 items = %d, %v; want 2", n, err)
	}

	visited = 0

	_, err := planread.Each(json.RawMessage(`[1,2,3]`), 2, "the list", visit)
	if !errors.Is(err, plansummary.ErrPlanTooLarge) || visited != 2 {
		t.Errorf("Each of 3 items = %v after %d items; want too large after 2", err, visited)
	}

	_, err = planread.Each(json.RawMessage(`{}`), 2, "the list", visit)
	if !errors.Is(err, plansummary.ErrPlanFormat) {
		t.Errorf("Each of an object = %v; want a format error", err)
	}
}

func TestValueLimit(t *testing.T) {
	t.Parallel()

	// The commas in a text are not values.
	quoted := json.RawMessage(`"\"` + strings.Repeat(",", planread.MaxElements+1) + `"`)
	if _, err := planread.Value(quoted, "the value"); err != nil {
		t.Errorf("a text with commas = %v; want no error", err)
	}

	many := json.RawMessage("[1" + strings.Repeat(",1", planread.MaxElements) + "]")
	if _, err := planread.Value(many, "the value"); !errors.Is(err, plansummary.ErrPlanTooLarge) {
		t.Errorf("a list of many values = %v; want too large", err)
	}
}

func TestValueKeepsLargeNumbers(t *testing.T) {
	t.Parallel()

	got, err := planread.Value(json.RawMessage(`12345678901234567890`), "the value")
	if err != nil || got != json.Number("12345678901234567890") {
		t.Errorf("Value = %v, %v; want the same number", got, err)
	}
}

func TestReadsOfAWrongType(t *testing.T) {
	t.Parallel()

	raw := json.RawMessage(`"hunter-two"`)

	_, fields := planread.Fields(raw, "the part")
	_, flag := planread.Flag(raw, "the part")
	_, text := planread.Text(json.RawMessage(`["hunter-two"]`), "the part")

	for name, err := range map[string]error{"Fields": fields, "Flag": flag, "Text": text} {
		if !errors.Is(err, plansummary.ErrPlanFormat) || strings.Contains(err.Error(), "hunter-two") {
			t.Errorf("%s = %v; want a format error with no part of the plan", name, err)
		}
	}
}

func TestEachFieldAndEachCutTheirParts(t *testing.T) {
	t.Parallel()

	raw := json.RawMessage(` { "a\\\"" : [1, {"b":"]}"}] , "c":"\\\\" ,"d" : -1.5e3 , "e":{}, "f":null } `)

	want := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}

	got, err := planread.Fields(raw, "the part")
	if err != nil || len(got) != len(want) {
		t.Fatalf("Fields = %v, %v; want %d fields", got, err, len(want))
	}

	for key, value := range want {
		if string(got[key]) != string(value) {
			t.Errorf("field %q = %s, want %s", key, got[key], value)
		}
	}

	var items []string

	count, err := planread.Each(got[`a\"`], 5, "the list", func(item json.RawMessage) error {
		items = append(items, string(item))

		return nil
	})
	if err != nil || count != 2 || strings.Join(items, "|") != `1|{"b":"]}"}` {
		t.Errorf("Each = %d, %q, %v", count, items, err)
	}
}

// TestCutPartsNeverPanic gives the reader of parts texts that are not JSON.
func TestCutPartsNeverPanic(t *testing.T) {
	t.Parallel()

	none := func(json.RawMessage) error { return nil }

	for _, text := range []string{
		`{`, `[`, `{"a`, `{"a\`, `{"a"`, `{"a":`, `{"a":1`, `{"a":1,`, `{"a" 1}`, `{1:2}`, `{,}`, `[1`, `[1 2]`, `[,]`, `["\`, `]`, ` `,
	} {
		if _, err := planread.Fields(json.RawMessage(text), "the part"); !errors.Is(err, plansummary.ErrPlanFormat) {
			t.Errorf("Fields(%q) = %v, want a format error", text, err)
		}

		_, err := planread.Each(json.RawMessage(text), 9, "the part", none)
		if !errors.Is(err, plansummary.ErrPlanFormat) {
			t.Errorf("Each(%q) = %v, want a format error", text, err)
		}
	}
}
