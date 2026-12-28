package tofuplan_test

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/plansummary"
	"opendustpan.org/opendustpan/internal/plansummary/plansummarytest"
	"opendustpan.org/opendustpan/internal/tofuplan"
)

// realPlan is the text of `tofu show -json` of OpenTofu 1.12.12 for
// testdata/summary/after.tf, on the state of testdata/summary/before.tf.
//
//go:embed testdata/summary/plan.json
var realPlan []byte

// planSecret is the value of the sensitive variable of realPlan.
const planSecret = "made-up-password"

// planWith returns a plan with one change of the resource "r.a".
func planWith(change string) []byte {
	return fmt.Appendf(
		nil,
		`{"format_version":"1.2","planned_values":{},"errored":false,"resource_changes":[{"address":"r.a","type":"r","change":%s}]}`,
		change,
	)
}

// fixtures returns the plans of the conformance suite.
func fixtures() plansummarytest.PlanFixtures {
	return plansummarytest.PlanFixtures{
		Tool: "opentofu",
		Readable: []plansummarytest.PlanFixture{
			{
				Name: "a real plan", Display: realPlan,
				Changes: []string{
					"replace terraform_data.created_first",
					"forget terraform_data.forgotten",
					"delete terraform_data.gone",
					"import terraform_data.imported",
					"move terraform_data.new",
					"replace terraform_data.replaced",
					"read data.terraform_remote_state.later",
					"create terraform_data.created",
					"create terraform_data.dependent",
					"update terraform_data.plain",
					"update terraform_data.secret",
				},
				UnknownValues: 13,
				Masked:        []string{"terraform_data.secret /output"},
				Secrets:       []string{planSecret},
			},
			{
				Name: "actions that no kind covers",
				Display: planWith(
					`{"actions":["forget","create"],"before":null,"after":null,"before_sensitive":false,"after_sensitive":false}`,
				),
				Changes:       []string{"unknown r.a"},
				UnknownValues: 0,
				Masked:        nil,
				Secrets:       nil,
			},
			{
				Name: "no changes", Display: []byte(`{"format_version":"1.2","planned_values":{},"errored":false}`),
				Changes: nil, UnknownValues: 0, Masked: nil, Secrets: nil,
			},
		},
		Hostile: hostilePlans(),
		Unreadable: map[string][]byte{
			"an empty document":  nil,
			"another document":   []byte(`{"steps":[]}`),
			"an unknown version": []byte(`{"format_version":"2.0","planned_values":{}}`),
			"only a version":     []byte(`{"format_version":"1.2"}`),
			"a cut plan":         []byte(`{"format_version":"1.2","configuration":{}}`),
			"a state": []byte(
				`{"format_version":"1.0","terraform_version":"1.12.12","values":{"root_module":{}}}`,
			),
			"a plan with a state":  []byte(`{"format_version":"1.2","planned_values":{},"values":{"root_module":{}}}`),
			"a plan with an error": []byte(`{"format_version":"1.2","planned_values":{},"errored":true}`),
			"deferred changes":     []byte(`{"format_version":"1.2","planned_values":{},"deferred_changes":[{}]}`),
			"a change of a text":   []byte(`{"format_version":"1.2","planned_values":{},"resource_changes":["x"]}`),
			"a change with no name": []byte(
				`{"format_version":"1.2","planned_values":{},"resource_changes":[{"change":{"actions":["create"]}}]}`,
			),
			"no action":             planWith(`{"actions":[]}`),
			"no list of actions":    planWith(`{"actions":"create"}`),
			"an action of a number": planWith(`{"actions":[1]}`),
			"an output of a text":   []byte(`{"format_version":"1.2","planned_values":{},"output_changes":{"a":"x"}}`),
			"a repeated mark": planWith(
				`{"actions":["create"],"after":{"a":"x"},"after_sensitive":{"a":true},"after_sensitive":{}}`,
			),
		},
	}
}

// hostilePlans returns plans whose marks are missing or do not fit.
func hostilePlans() []plansummarytest.PlanFixture {
	const secret = "hunter-two"

	cases := []struct{ name, after, marks, path string }{
		{"no marks", `{"a":"hunter-two"}`, "", ""},
		{"null marks", `{"a":"hunter-two"}`, `,"after_sensitive":null`, ""},
		{"false for an object", `{"a":"hunter-two"}`, `,"after_sensitive":false`, ""},
		{"a list for an object", `{"a":"hunter-two"}`, `,"after_sensitive":[]`, ""},
		{"a text for an object", `{"a":"hunter-two"}`, `,"after_sensitive":"no"`, ""},
		{"the key in another case", `{"a":"hunter-two"}`, `,"after_sensitive":{"a":true},"AFTER_SENSITIVE":{}`, "/a"},
		{"a text for a mark", `{"a":"hunter-two"}`, `,"after_sensitive":{"a":"true"}`, "/a"},
		{"a null for a mark", `{"a":"hunter-two"}`, `,"after_sensitive":{"a":null}`, "/a"},
		{"no mark for an object", `{"a":{"b":"hunter-two"}}`, `,"after_sensitive":{}`, "/a"},
		{"no mark for a list", `{"a":["hunter-two"]}`, `,"after_sensitive":{}`, "/a"},
		{"a short list of marks", `{"a":["x","hunter-two"]}`, `,"after_sensitive":{"a":[false]}`, "/a"},
		{"a long list of marks", `{"a":["hunter-two"]}`, `,"after_sensitive":{"a":[false,true]}`, "/a"},
		{"marks for a text", `{"a":"hunter-two"}`, `,"after_sensitive":{"a":{"b":true}}`, "/a"},
		{"a mark on another key", `{"a":"hunter-two"}`, `,"after_sensitive":{"b":true}`, ""},
		{"a mark above the value", `{"a":{"b":["hunter-two"]}}`, `,"after_sensitive":{"a":true}`, "/a"},
		{"a mark on the resource", `{"a":"hunter-two"}`, `,"after_sensitive":true`, ""},
		{"a mark in a list", `{"a":["x","hunter-two"]}`, `,"after_sensitive":{"a":[false,true]}`, "/a/1"},
		{"a copy with no mark", `{"a":"hunter-two","b":"hunter-two"}`, `,"after_sensitive":{"a":true}`, "/b"},
		{"a copy as a key", `{"a":"hunter-two","b":{"hunter-two":"x"}}`, `,"after_sensitive":{"a":true,"b":{}}`, "/b"},
		{
			"a copy in a list",
			`{"a":{"k":"hunter-two"},"b":["hunter-two"]}`,
			`,"after_sensitive":{"a":true,"b":[false]}`,
			"/b/0",
		},
		{
			"an unknown value of another shape", `{"a":["hunter-two"]}`,
			`,"after_sensitive":{"a":[true]},"after_unknown":{"a":{"x":true}}`, "/a",
		},
	}

	out := make([]plansummarytest.PlanFixture, 0, len(cases)+1)

	for _, tc := range cases {
		out = append(out, plansummarytest.PlanFixture{
			Name: tc.name,
			Display: planWith(`{"actions":["create"],"before":null,"before_sensitive":false,"after":` +
				tc.after + tc.marks + `}`),
			Changes: nil, UnknownValues: 0, Masked: []string{"r.a " + tc.path}, Secrets: []string{secret},
		})
	}

	return append(out,
		plansummarytest.PlanFixture{
			Name: "a mark on one side only",
			Display: planWith(`{"actions":["update"],"before":{"a":"hunter-two"},"after":{"a":"other"},` +
				`"before_sensitive":{},"after_sensitive":{"a":true}}`),
			Changes: nil, UnknownValues: 0, Masked: []string{"r.a /a"}, Secrets: []string{secret, "other"},
		},
		plansummarytest.PlanFixture{
			Name: "a copy of a sensitive variable",
			Display: []byte(`{"format_version":"1.2","planned_values":{},"variables":{"p":{"value":"hunter-two"}},` +
				`"configuration":{"root_module":{"variables":{"p":{"sensitive":true}}}},"resource_changes":[` +
				`{"address":"r.a","change":{"actions":["create"],"after":{"a":"hunter-two"},"before_sensitive":false,"after_sensitive":{}}}]}`),
			Changes: nil, UnknownValues: 0, Masked: []string{"r.a /a"}, Secrets: []string{secret},
		},
		plansummarytest.PlanFixture{
			Name: "a copy of a sensitive output",
			Display: []byte(
				`{"format_version":"1.2","planned_values":{},"output_changes":{"o":{"actions":["create"],"after":"hunter-two","after_sensitive":true}},` +
					`"resource_changes":[{"address":"r.a","change":{"actions":["create"],"after":{"a":"hunter-two"},"before_sensitive":false,"after_sensitive":{}}}]}`,
			),
			Changes:       nil,
			UnknownValues: 0,
			Masked:        []string{"r.a /a"},
			Secrets:       []string{secret},
		},
	)
}

func TestSummaryReader(t *testing.T) {
	t.Parallel()

	plansummarytest.RunPlanReader(t, tofuplan.SummaryReader{}, fixtures())
}

func TestSummaryRevealer(t *testing.T) {
	t.Parallel()

	plansummarytest.RunPlanRevealer(t, tofuplan.SummaryRevealer{}, fixtures())
}

func TestSummarizeRealPlan(t *testing.T) {
	t.Parallel()

	summary, err := tofuplan.SummaryReader{}.Summarize(t.Context(), bytes.NewReader(realPlan))
	if err != nil {
		t.Fatalf("Summarize: %v", err)
	}

	if *summary.Outputs != 1 || *summary.Drift != 0 {
		t.Errorf("outputs = %d, drift = %d; want 1 and 0", *summary.Outputs, *summary.Drift)
	}

	type row struct {
		order     plansummary.ReplaceOrder
		movedFrom string
		importing bool
	}

	got := map[string]row{}

	for i := range summary.Changes {
		if c := &summary.Changes[i]; c.Order != "" || c.MovedFrom != "" || c.Importing {
			got[c.Address] = row{c.Order, c.MovedFrom, c.Importing}
		}
	}

	want := map[string]row{
		"terraform_data.created_first": {plansummary.ReplaceCreateFirst, "", false},
		"terraform_data.replaced":      {plansummary.ReplaceDeleteFirst, "", false},
		"terraform_data.new":           {"", "terraform_data.old", false},
		"terraform_data.imported":      {"", "", true},
	}
	if !maps.Equal(got, want) {
		t.Errorf("orders, moves and imports = %v, want %v", got, want)
	}
}

// TestSummaryKinds checks each action with a move and with an import.
func TestSummaryKinds(t *testing.T) {
	t.Parallel()

	cases := []struct {
		actions                string
		plain, moved, imported plansummary.ChangeKind
		toolAction             string
	}{
		{`["create"]`, plansummary.ChangeCreate, plansummary.ChangeCreate, plansummary.ChangeImport, ""},
		{`["read"]`, plansummary.ChangeRead, plansummary.ChangeRead, plansummary.ChangeImport, ""},
		{`["update"]`, plansummary.ChangeUpdate, plansummary.ChangeMove, plansummary.ChangeImport, ""},
		{`["no-op"]`, "", plansummary.ChangeMove, plansummary.ChangeImport, ""},
		{`["delete"]`, plansummary.ChangeDelete, plansummary.ChangeDelete, plansummary.ChangeDelete, ""},
		{`["forget"]`, plansummary.ChangeForget, plansummary.ChangeForget, plansummary.ChangeForget, ""},
		{`["create","delete"]`, plansummary.ChangeReplace, plansummary.ChangeReplace, plansummary.ChangeReplace, ""},
		{
			`["forget","create"]`,
			plansummary.ChangeUnknown,
			plansummary.ChangeUnknown,
			plansummary.ChangeUnknown,
			"forget,create",
		},
		{`["Explode"]`, plansummary.ChangeUnknown, plansummary.ChangeUnknown, plansummary.ChangeUnknown, ""},
		{`["no-op\u001b[2J"]`, plansummary.ChangeUnknown, plansummary.ChangeUnknown, plansummary.ChangeUnknown, ""},
		{`["a","b","c","d","e"]`, plansummary.ChangeUnknown, plansummary.ChangeUnknown, plansummary.ChangeUnknown, ""},
	}

	for _, tc := range cases {
		for _, variant := range []struct {
			name, resource, change string
			want                   plansummary.ChangeKind
		}{
			{"plain", "", "", tc.plain},
			{"moved", `"previous_address":"r.b",`, "", tc.moved},
			{"importing", "", `"importing":{"id":"x"},`, tc.imported},
		} {
			body := fmt.Sprintf(
				`{"format_version":"1.2","planned_values":{},"resource_changes":[{"address":"r.a",%s"change":{%s"actions":%s}}]}`,
				variant.resource,
				variant.change,
				tc.actions,
			)

			summary, err := tofuplan.SummaryReader{}.Summarize(t.Context(), strings.NewReader(body))
			if err != nil {
				t.Errorf("%s %s: %v", variant.name, tc.actions, err)

				continue
			}

			var got plansummary.ResourceChange
			if len(summary.Changes) > 0 {
				got = summary.Changes[0]
			}

			if got.Kind != variant.want || got.ToolAction != tc.toolAction {
				t.Errorf(
					"%s %s = %q, %q; want %q, %q",
					variant.name,
					tc.actions,
					got.Kind,
					got.ToolAction,
					variant.want,
					tc.toolAction,
				)
			}
		}
	}
}

// TestSummaryUnknownBehindMask checks that a mask never hides that a value is
// open.
func TestSummaryUnknownBehindMask(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ marks, unknown string }{
		"a mark above":            {`{"a":true}`, `{"a":{"c":true}}`},
		"no mark":                 {`{}`, `{"a":{"c":true}}`},
		"a mark beside":           {`{"a":{"b":true}}`, `{"a":{"c":true}}`},
		"a flag of another shape": {`{"a":{}}`, `{"a":[true]}`},
	} {
		body := planWith(`{"actions":["create"],"before":null,"before_sensitive":false,"after":{"a":{"b":"x"}},` +
			`"after_unknown":` + tc.unknown + `,"after_sensitive":` + tc.marks + `}`)

		summary, err := tofuplan.SummaryReader{}.Summarize(t.Context(), bytes.NewReader(body))
		if err != nil || len(summary.Changes) != 1 || summary.Changes[0].UnknownValues != 1 {
			t.Errorf("%s: %+v, %v; want one unknown value", name, summary, err)
		}
	}
}

// TestSummaryUnknownSensitive checks that an unknown value says also that it is
// masked and whether the plan holds a part of it, and that no part shows.
func TestSummaryUnknownSensitive(t *testing.T) {
	t.Parallel()

	const (
		sensitive    = plansummary.MaskSensitive
		unclassified = plansummary.MaskUnclassified
	)

	for name, tc := range map[string]struct {
		before, after, marks, unknown string
		reason                        plansummary.MaskReason
		hidden                        bool
	}{
		"a sensitive object with one unknown part": {
			`null`, `{"a":{"user":"zq-user"}}`, `{"a":true}`, `{"a":{"id":true}}`, sensitive, true,
		},
		"a sensitive list with one unknown item": {
			`null`, `{"a":["zq-user",null]}`, `{"a":true}`, `{"a":[false,true]}`, sensitive, true,
		},
		"a sensitive object that holds no value": {
			`null`, `{"a":{"user":null,"tags":[null]}}`, `{"a":true}`, `{"a":{"id":true}}`, sensitive, false,
		},
		"a sensitive value that is unknown in full": {`null`, `{}`, `{"a":true}`, `{"a":true}`, sensitive, false},
		"an unknown value beside a sensitive one": {
			`{"a":"zq-user"}`, `{}`, `{"a":true}`, `{"a":true}`, sensitive, false,
		},
		"marks of another shape": {
			`null`, `{"a":{"user":"zq-user"}}`, `{"a":["x"]}`, `{"a":{"id":true}}`, sensitive, true,
		},
		"no marks": {
			`null`, `{"a":{"user":"zq-user"}}`, `null`, `{"a":{"id":true}}`, unclassified, true,
		},
		"an unknown value that is not sensitive": {`null`, `{}`, `{}`, `{"a":true}`, "", false},
	} {
		beforeMarks := tc.marks
		if tc.before == "null" {
			beforeMarks = "false"
		}

		body := planWith(`{"actions":["update"],"before":` + tc.before + `,"before_sensitive":` + beforeMarks +
			`,"after":` + tc.after + `,"after_unknown":` + tc.unknown + `,"after_sensitive":` + tc.marks + `}`)

		summary, err := tofuplan.SummaryReader{}.Summarize(t.Context(), bytes.NewReader(body))
		if err != nil || len(summary.Changes) != 1 || len(summary.Changes[0].Values) != 1 {
			t.Errorf("%s: %+v, %v; want one value", name, summary, err)

			continue
		}

		got := summary.Changes[0].Values[0]
		if got.After.State() != plansummary.ValueUnknown || got.After.Reason() != tc.reason ||
			got.After.HiddenPart() != tc.hidden {
			t.Errorf("%s: after = %s %q, hidden part %t; want unknown %q, %t",
				name, got.After.State(), got.After.Reason(), got.After.HiddenPart(), tc.reason, tc.hidden)
		}

		if got.Before.JSON() != nil || got.After.JSON() != nil || got.Before.HiddenPart() {
			t.Errorf("%s: a side shows its content: %s, %s", name, got.Before.JSON(), got.After.JSON())
		}
	}
}

// TestUnknownPartWithNoMask checks a text that becomes an object with an unknown
// part, in the summary and in the reveal. Nothing is masked, so both show the
// text. Both say that the plan holds a part of the object, and do not show it.
func TestUnknownPartWithNoMask(t *testing.T) {
	t.Parallel()

	body := planWith(`{"actions":["update"],"before":{"a":"zq-old"},"before_sensitive":{},` +
		`"after":{"a":{"user":"zq-user"}},"after_unknown":{"a":{"id":true}},"after_sensitive":{"a":{}}}`)

	for reader, read := range map[string]func(context.Context, io.Reader) (plansummary.UnitSummary, error){
		"summary": tofuplan.SummaryReader{}.Summarize, "reveal": tofuplan.SummaryRevealer{}.Reveal,
	} {
		summary, err := read(t.Context(), bytes.NewReader(body))
		if err != nil || len(summary.Changes) != 1 || len(summary.Changes[0].Values) != 1 {
			t.Fatalf("%s: %+v, %v; want one value", reader, summary, err)
		}

		got := summary.Changes[0].Values[0]
		if string(got.Before.JSON()) != `"zq-old"` {
			t.Errorf("%s: before = %s, want the old text", reader, got.Before.JSON())
		}

		if got.After.State() != plansummary.ValueUnknown || got.After.Reason() != "" || !got.After.HiddenPart() ||
			got.After.JSON() != nil {
			t.Errorf(
				"%s: after = %s %q, hidden part %t, content %s; want unknown, no reason, a hidden part, no content",
				reader,
				got.After.State(),
				got.After.Reason(),
				got.After.HiddenPart(),
				got.After.JSON(),
			)
		}
	}
}

func TestSummaryTooLarge(t *testing.T) {
	t.Parallel()

	change := `{"address":"a","change":{"actions":["no-op"]}}`
	body := `{"format_version":"1.2","planned_values":{},"resource_changes":[` + change +
		strings.Repeat(","+change, plansummary.MaxSummaryChanges) + `]}`

	_, err := tofuplan.SummaryReader{}.Summarize(t.Context(), strings.NewReader(body))
	if !errors.Is(err, plansummary.ErrPlanTooLarge) {
		t.Errorf("error = %v, want ErrPlanTooLarge", err)
	}
}

// TestRevealShowsBothSides checks that a reveal does not mask the side beside
// an unknown value.
func TestRevealShowsBothSides(t *testing.T) {
	t.Parallel()

	summary, err := tofuplan.SummaryRevealer{}.Reveal(t.Context(), bytes.NewReader(realPlan))
	if err != nil {
		t.Fatalf("Reveal: %v", err)
	}

	i := slices.IndexFunc(summary.Changes, func(c plansummary.ResourceChange) bool {
		return c.Address == "terraform_data.secret"
	})
	if i < 0 || len(summary.Changes[i].Values) == 0 {
		t.Fatal("the reveal does not list the change of terraform_data.secret")
	}

	var output struct {
		Password string `json:"password"`
	}

	first := summary.Changes[i].Values[0]
	if err := json.Unmarshal(first.Before.JSON(), &output); err != nil || output.Password != planSecret {
		t.Errorf("%s before = %s; want the value", first.Path, first.Before.JSON())
	}
}

func TestSummaryMaskReasons(t *testing.T) {
	t.Parallel()

	for marks, want := range map[string]plansummary.MaskReason{
		`{"a":true}`: plansummary.MaskSensitive, `{"a":"yes"}`: plansummary.MaskUnclassified,
	} {
		body := planWith(
			`{"actions":["create"],"before_sensitive":false,"after":{"a":"x"},"after_sensitive":` + marks + `}`,
		)

		summary, err := tofuplan.SummaryReader{}.Summarize(t.Context(), bytes.NewReader(body))
		if err != nil || len(summary.Changes) != 1 || len(summary.Changes[0].Values) != 1 {
			t.Fatalf("Summarize with the marks %s = %+v, %v; want one value", marks, summary, err)
		}

		if got := summary.Changes[0].Values[0].After.Reason(); got != want {
			t.Errorf("reason with the marks %s = %q, want %q", marks, got, want)
		}
	}
}
