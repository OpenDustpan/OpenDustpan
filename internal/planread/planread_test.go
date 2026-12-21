package planread_test

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"opendustpan.org/opendustpan/internal/planread"
	"opendustpan.org/opendustpan/pkg/changeorder"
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
		{"an empty document", strings.NewReader(""), 0, changeorder.ErrPlanFormat},
		{"a list", strings.NewReader(`["` + secret + `"]`), 0, changeorder.ErrPlanFormat},
		{"cut text", strings.NewReader(`{"a":"` + secret), 0, changeorder.ErrPlanFormat},
		{"two documents", strings.NewReader(`{"a":"` + secret + `"}{}`), 0, changeorder.ErrPlanFormat},
		{
			"a repeated key",
			strings.NewReader(`{"a":{"` + secret + `":1,"` + secret + `":2}}`),
			0,
			changeorder.ErrPlanFormat,
		},
		{"bad UTF-8", strings.NewReader("{\"a\":\"" + secret + "\xff\"}"), 0, changeorder.ErrPlanFormat},
		{"one byte above the limit", strings.NewReader(`{"a":"b"}`), 8, changeorder.ErrPlanTooLarge},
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
	if !errors.Is(err, changeorder.ErrPlanTooLarge) || visited != 2 {
		t.Errorf("Each of 3 items = %v after %d items; want too large after 2", err, visited)
	}

	_, err = planread.Each(json.RawMessage(`{}`), 2, "the list", visit)
	if !errors.Is(err, changeorder.ErrPlanFormat) {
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
	if _, err := planread.Value(many, "the value"); !errors.Is(err, changeorder.ErrPlanTooLarge) {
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
		if !errors.Is(err, changeorder.ErrPlanFormat) || strings.Contains(err.Error(), "hunter-two") {
			t.Errorf("%s = %v; want a format error with no part of the plan", name, err)
		}
	}
}
