package tofuplan_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/plansummary"
	"opendustpan.org/opendustpan/internal/tofuplan"
)

// readPlan returns the summary of a plan with one change of the type
// resourceType, and the text of the whole summary.
func readPlan(t *testing.T, body string) (plansummary.UnitSummary, string) {
	t.Helper()

	summary, err := tofuplan.SummaryReader{}.Summarize(t.Context(), strings.NewReader(body))
	if err != nil {
		t.Fatalf("Summarize(%.300s): %v", body, err)
	}

	var text strings.Builder

	for i := range summary.Changes {
		c := &summary.Changes[i]
		fmt.Fprintf(&text, "%s %s %s\n", c.Kind, c.Address, c.ToolAction)

		for j := range c.Values {
			v := &c.Values[j]
			if v.After.State() == plansummary.ValueUnknown {
				fmt.Fprintf(&text, "%s unknown\n", v.Path)

				continue
			}

			fmt.Fprintf(&text, "%s %s %s\n", v.Path, v.Before.JSON(), v.After.JSON())
		}
	}

	return summary, text.String()
}

// TestSummaryMasksCopies gives the reader copies of a sensitive value that
// OpenTofu does not mark.
func TestSummaryMasksCopies(t *testing.T) {
	t.Parallel()

	const update = `"actions":["update"],`

	resource := func(kind, change string) string {
		return `{"address":"r.a","type":"` + kind + `","change":{` + change + `}}`
	}
	changes := func(items ...string) string {
		return `{"format_version":"1.2","planned_values":{},"resource_changes":[` + strings.Join(items, ",") + `]`
	}
	plain := func(value string) string {
		return resource(
			"r",
			`"actions":["create"],"before_sensitive":false,"after_sensitive":{},"after":{"b":`+value+`}`,
		)
	}

	for name, tc := range map[string]struct{ body, secret string }{
		"the keys of a sensitive map, in the output of terraform_data": {
			changes(resource("terraform_data", update+`"before":{"input":{"zqkey":true},"output":{"zqkey":true}},`+
				`"after":{"input":{"other":true},"output":{"other":true}},"before_sensitive":{"input":true,"output":{}},`+
				`"after_sensitive":{"input":true,"output":{}}`)) + `}`, "zqkey",
		},
		"another output of terraform_data than its input": {
			changes(resource("terraform_data", update+`"before":{"input":{"p":"other"},"output":{"p":"zqold"}},"after":null,`+
				`"before_sensitive":{"input":{"p":true},"output":{}},"after_sensitive":false`)) + `}`, "zqold",
		},
		"a short text in one resource": {
			changes(resource("r", update+`"before":{"a":"zq7","b":"zq7"},"after":{"a":"x","b":"x"},`+
				`"before_sensitive":{"a":true},"after_sensitive":{"a":true}`)) + `}`, "zq7",
		},
		"a boolean in one resource": {
			changes(resource("r", update+`"before":{"a":false,"b":false},"after":{"a":true,"b":true},`+
				`"before_sensitive":{"a":true},"after_sensitive":{"a":true}`)) + `}`, "true",
		},
		"a key of a sensitive map, in another map of the resource": {
			changes(resource("r", update+`"before":null,"after":{"a":{"zqk":1},"b":{"zqk":2}},`+
				`"before_sensitive":false,"after_sensitive":{"a":true,"b":{}}`)) + `}`, "zqk",
		},
		"a key that the plan leaves open": {
			changes(resource("r", update+`"before":null,"after":{"a":"zqopen","m":{}},"after_unknown":{"m":{"zqopen":true}},`+
				`"before_sensitive":false,"after_sensitive":{"a":true,"m":{}}`)) + `}`, "zqopen",
		},
		"a number in another form": {
			changes(resource("r", update+`"before":null,"after":{"a":1000000,"b":1e6},`+
				`"before_sensitive":false,"after_sensitive":{"a":true,"b":false}`)) + `}`, "1e6",
		},
		"a value under a mark of another type": {
			changes(resource("r", update+`"before":null,"after":{"a":"zqodd","b":"zqodd"},`+
				`"before_sensitive":false,"after_sensitive":{"a":"yes"}`)) + `}`, "zqodd",
		},
		"a value whose marks are for an object": {
			changes(resource("r", update+`"before":null,"after":{"a":"zqmis","b":"zqmis"},`+
				`"before_sensitive":false,"after_sensitive":{"a":{"c":true}}`)) + `}`, "zqmis",
		},
		"a whole list in another resource": {
			changes(resource("r", update+`"before":null,"after":{"a":["zq"]},"before_sensitive":false,"after_sensitive":{"a":true}`),
				resource("r", update+`"before":null,"after":{"b":["zq"]},"before_sensitive":false,"after_sensitive":{"b":[false]}`),
			) + `}`, `"zq"`,
		},
		"a value that only the drift marks": {
			changes(plain(`"zqdrift"`)) + `,"resource_drift":[` + resource("r", update+
				`"before":{"a":"zqdrift"},"before_sensitive":{"a":true}`) + `]}`, "zqdrift",
		},
		"a value that only the prior state marks": {
			changes(plain(`"zqprior"`)) + `,"prior_state":{"values":{"root_module":{"child_modules":[{"resources":[` +
				`{"values":{"a":"zqprior"},"sensitive_values":{"a":true}}]}]}}}}`, "zqprior",
		},
		"a value that only the planned values mark": {
			strings.Replace(changes(plain(`"zqplanned"`)), `"planned_values":{}`,
				`"planned_values":{"outputs":{"o":{"sensitive":true,"value":"zqplanned"}}}`, 1) + `}`,
			"zqplanned",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if !strings.Contains(tc.body, tc.secret) {
				t.Fatal("the plan does not hold the secret")
			}

			if _, text := readPlan(t, tc.body); strings.Contains(text, tc.secret) {
				t.Errorf("the summary holds %s:\n%s", tc.secret, text)
			}
		})
	}
}

// TestSummaryKeepsPlainNames checks that a secret equal to the name of an
// attribute does not hide the resource.
func TestSummaryKeepsPlainNames(t *testing.T) {
	t.Parallel()

	_, text := readPlan(t, string(planWith(`{"actions":["update"],"before":{"tags":"x","p":"tags"},`+
		`"after":{"tags":"y","p":"tags"},"before_sensitive":{"p":true},"after_sensitive":{"p":true}}`)))
	if !strings.Contains(text, `/tags "x" "y"`) {
		t.Errorf("summary = %s; want the change of /tags", text)
	}
}

// TestSummaryNeverHidesAChange checks the changes that a broken or an unusual
// plan could hide.
func TestSummaryNeverHidesAChange(t *testing.T) {
	t.Parallel()

	const marks = `,"before_sensitive":{},"after_sensitive":{}}`

	for name, tc := range map[string]struct{ change, want string }{
		"a no-op with other values": {
			`{"actions":["no-op"],"before":{"a":1},"after":{"a":2}` + marks, "unknown r.a no-op\n/a 1 2\n",
		},
		"a no-op with an open value": {
			`{"actions":["no-op"],"before":{},"after":{},"after_unknown":{"a":true}` + marks, "unknown r.a no-op\n/a unknown\n",
		},
		"a no-op": {`{"actions":["no-op"],"before":{"a":1},"after":{"a":1}` + marks, ""},
		"two actions in one text": {
			`{"actions":["create,delete"],"before":null,"after":null` + marks, "unknown r.a \n",
		},
	} {
		if _, text := readPlan(t, string(planWith(tc.change))); text != tc.want {
			t.Errorf("%s = %q, want %q", name, text, tc.want)
		}
	}

	summary, _ := readPlan(
		t,
		`{"format_version":"1.2","planned_values":{},"output_changes":{"o":{"actions":["no-op"],"before":1,"after":2},`+
			`"p":{"actions":["no-op"],"before":1,"after":1}}}`,
	)
	if *summary.Outputs != 1 {
		t.Errorf("outputs = %d, want the one that differs", *summary.Outputs)
	}

	summary, _ = readPlan(
		t,
		`{"format_version":"1.2","planned_values":{},"resource_changes":[{"address":"r.a","deposed":"abcd1234",`+
			`"change":{"actions":["delete"]}}]}`,
	)
	if summary.Changes[0].Deposed != "abcd1234" {
		t.Errorf("deposed = %q, want the key", summary.Changes[0].Deposed)
	}
}

// TestSummaryStopsWithTheContext checks a plan with no resource change.
func TestSummaryStopsWithTheContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	for _, part := range []string{
		`"resource_drift":[{}]`, `"output_changes":{"o":{"actions":["create"]}}`, `"resource_changes":[{}]`,
	} {
		body := `{"format_version":"1.2","planned_values":{},` + part + `}`

		_, err := tofuplan.SummaryRevealer{}.Reveal(ctx, strings.NewReader(body))
		if !errors.Is(err, context.Canceled) {
			t.Errorf("%s = %v, want the error of the context", part, err)
		}
	}
}

// TestSummaryLimitsTheSensitiveValues gives the reader more sensitive values
// than it keeps.
func TestSummaryLimitsTheSensitiveValues(t *testing.T) {
	t.Parallel()

	const perChange = 200_000

	var body strings.Builder

	body.WriteString(`{"format_version":"1.2","planned_values":{},"resource_drift":[{}`)

	for i := range 3 {
		body.WriteString(`,{"change":{"actions":["update"],"after_sensitive":true,"after":[0`)

		for j := range perChange {
			fmt.Fprintf(&body, ",%d", 1_000_000+i*perChange+j)
		}

		body.WriteString(`]}}`)
	}

	body.WriteString(`]}`)

	_, err := tofuplan.SummaryReader{}.Summarize(t.Context(), strings.NewReader(body.String()))
	if !errors.Is(err, plansummary.ErrPlanTooLarge) {
		t.Errorf("error = %v, want ErrPlanTooLarge", err)
	}
}
