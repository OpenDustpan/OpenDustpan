package pulumiplan_test

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/plansummary"
	"opendustpan.org/opendustpan/internal/plansummary/plansummarytest"
	"opendustpan.org/opendustpan/internal/pulumiplan"
)

// realPreview is the text of `pulumi preview --json --show-sames` of Pulumi
// 3.262.0 for testdata/after.yaml, on the state of testdata/before.yaml.
//
//go:embed testdata/preview.json
var realPreview []byte

const (
	urnPrefix = "urn:pulumi:dev::summary::"
	computed  = "04da6b54-80e4-46f7-96ec-b56ff0331ba9"
	sigKey    = "4dabf18193072939515e22adb298388d"
	secretSig = "1b47061264138c4ac30d75fd1eb44270"
)

// previewWith returns a preview with the given steps.
func previewWith(steps ...string) []byte {
	return []byte(`{"changeSummary":{},"steps":[` + strings.Join(steps, ",") + `]}`)
}

// createOf returns a create step of the resource "r::a" with the inputs.
func createOf(inputs string) string {
	return `{"op":"create","urn":"` + urnPrefix + `r::a","newState":{"type":"r","inputs":` + inputs + `}}`
}

// stepOf returns a step of the resource "r::a" with the text of its states.
func stepOf(op, states string) string {
	return `{"op":"` + op + `","urn":"` + urnPrefix + `r::a"` + states + `}`
}

func fixtures() plansummarytest.PlanFixtures {
	const address = urnPrefix + "r::a"

	hostile := func(name, inputs, path string) plansummarytest.PlanFixture {
		return plansummarytest.PlanFixture{
			Name: name, Display: previewWith(createOf(inputs)), Changes: nil, UnknownValues: 0,
			Masked: []string{address + " " + path}, Secrets: []string{"hunter-two"},
		}
	}

	return plansummarytest.PlanFixtures{
		Tool: "pulumi",
		Readable: []plansummarytest.PlanFixture{
			{
				Name: "a real preview", Display: realPreview,
				Changes: []string{
					"replace " + urnPrefix + "random:index/randomPet:RandomPet::replaced",
					"move " + urnPrefix + "random:index/randomPet:RandomPet::new",
					"import " + urnPrefix + "random:index/randomString:RandomString::imported",
					"delete " + urnPrefix + "random:index/randomPet:RandomPet::gone",
					"update " + urnPrefix + "command:local:Command::updated",
					"create " + urnPrefix + "random:index/randomPet:RandomPet::created",
				},
				UnknownValues: 1,
				Masked:        []string{urnPrefix + "command:local:Command::updated /inputs/environment/PASSWORD"},
				Secrets:       nil,
			},
			{
				Name:    "an operation that no kind covers",
				Display: previewWith(stepOf("teleport", ""), createOf(`{}`)),
				Changes: []string{
					"unknown " + address,
					"create " + address,
				},
				UnknownValues: 0,
				Masked:        nil,
				Secrets:       nil,
			},
			{
				Name:          "no changes",
				Display:       previewWith(stepOf("same", `,"oldState":{"urn":"`+address+`"},"newState":{}`)),
				Changes:       nil,
				UnknownValues: 0,
				Masked:        nil,
				Secrets:       nil,
			},
		},
		Hostile: []plansummarytest.PlanFixture{
			hostile(
				"an encrypted secret",
				`{"a":{"`+sigKey+`":"`+secretSig+`","ciphertext":"hunter-two"}}`,
				"/inputs/a",
			),
			hostile(
				"a secret in plain text",
				`{"a":[{"`+sigKey+`":"`+secretSig+`","plaintext":"hunter-two"}]}`,
				"/inputs/a/0",
			),
			hostile("an unknown signature", `{"a":{"`+sigKey+`":"0000","value":"hunter-two"}}`, "/inputs/a"),
			hostile("a signature that is no text", `{"a":{"`+sigKey+`":["x"],"value":"hunter-two"}}`, "/inputs/a"),
			hostile("a signature on the inputs", `{"`+sigKey+`":"`+secretSig+`","plaintext":"hunter-two"}`, "/inputs"),
			{
				Name: "a secret on one side only",
				Display: previewWith(stepOf("update",
					`,"oldState":{"inputs":{"a":"hunter-two"}},"newState":{"inputs":{"a":"[secret]"}}`)),
				Changes:       nil,
				UnknownValues: 0,
				Masked:        []string{address + " /inputs/a"},
				Secrets:       []string{"hunter-two"},
			},
		},
		Unreadable: map[string][]byte{
			"an empty document":       nil,
			"an OpenTofu plan":        []byte(`{"format_version":"1.2","resource_changes":[]}`),
			"steps that are no list":  []byte(`{"steps":{}}`),
			"a step of a text":        previewWith(`"x"`),
			"no operation":            previewWith(`{"urn":"` + address + `"}`),
			"no URN":                  previewWith(`{"op":"create"}`),
			"a name that is no URN":   previewWith(`{"op":"create","urn":"a"}`),
			"inputs of a text":        previewWith(createOf(`"x"`)),
			"a preview with an error": []byte(`{"steps":[],"diagnostics":[{"severity":"error"}]}`),
			"a corrupt preview":       []byte(`{"steps":[],"maybeCorrupt":true}`),
			"a stream of events":      []byte("{\"sequence\":0,\"steps\":[]}\n{\"sequence\":1}"),
			"no count of changes":     []byte(`{"steps":[` + createOf(`{}`) + `]}`),
			"a delete that is counted and not listed": []byte(
				`{"changeSummary":{"create":1,"delete":7},"steps":[` + createOf(`{}`) + `]}`,
			),
			"a count that is no number": []byte(`{"changeSummary":{"delete":"7"},"steps":[]}`),
			"a repeated key":            []byte(`{"steps":[],"steps":[]}`),
		},
	}
}

func TestSummaryReader(t *testing.T) {
	t.Parallel()

	plansummarytest.RunPlanReader(t, pulumiplan.SummaryReader{}, fixtures())
}

func TestSummaryRevealer(t *testing.T) {
	t.Parallel()

	plansummarytest.RunPlanRevealer(t, pulumiplan.SummaryRevealer{}, fixtures())
}

// render returns each change as "kind movedFrom importing toolAction: values".
func render(t *testing.T, body []byte) []string {
	t.Helper()

	summary, err := pulumiplan.SummaryReader{}.Summarize(t.Context(), bytes.NewReader(body))
	if err != nil {
		t.Fatalf("Summarize: %v", err)
	}

	out := make([]string, 0, len(summary.Changes))

	for i := range summary.Changes {
		c := &summary.Changes[i]
		line := []string{fmt.Sprintf("%s %q %t %q:",
			c.Kind, strings.TrimPrefix(c.MovedFrom, urnPrefix), c.Importing, c.ToolAction)}

		for j := range c.Values {
			v := &c.Values[j]
			line = append(line, fmt.Sprintf("%s %s%s>%s%s", v.Path,
				v.Before.State(), v.Before.Reason(), v.After.State(), v.After.Reason()))
		}

		out = append(out, strings.Join(line, " "))
	}

	return out
}

func TestSummarySteps(t *testing.T) {
	t.Parallel()

	const (
		states = `,"oldState":{"urn":"` + urnPrefix + `r::a","inputs":{"a":1}},"newState":{"inputs":{"a":2}}`
		moved  = `,"oldState":{"urn":"` + urnPrefix + `r::b","inputs":{"a":1}},"newState":{"inputs":{"a":2}}`
		old    = `,"oldState":{"urn":"` + urnPrefix + `r::a","inputs":{"a":1}}`
	)

	cases := []struct {
		name  string
		steps []string
		want  []string
	}{
		{"an update", []string{stepOf("update", states)}, []string{`update "" false "": /inputs/a value>value`}},
		{
			"a moved update",
			[]string{stepOf("update", moved)},
			[]string{`update "r::b" false "": /inputs/a value>value`},
		},
		{"a move", []string{stepOf("same", moved)}, []string{`move "r::b" false "": /inputs/a value>value`}},
		{"a discard", []string{stepOf("discard", old)}, []string{`forget "" false "": /inputs/a value>absent`}},
		{
			"a pending replace",
			[]string{stepOf("remove-pending-replace", old)},
			[]string{`delete "" false "": /inputs/a value>absent`},
		},
		{
			"a read",
			[]string{stepOf("read", `,"newState":{"inputs":{"a":2}}`)},
			[]string{`read "" false "": /inputs/a absent>value`},
		},
		{
			"an import that replaces",
			[]string{stepOf("import-replacement", states)},
			[]string{`replace "" true "": /inputs/a value>value`},
		},
		{
			"the three steps of one replacement",
			[]string{stepOf("create-replacement", states), stepOf("replace", states), stepOf("delete-replaced", old)},
			[]string{`replace "" false "": /inputs/a value>value`},
		},
		{
			"a delete before the create",
			[]string{stepOf("delete-replaced", old), stepOf("replace", states)},
			[]string{`replace "" false "": /inputs/a value>value`},
		},
		{
			"a delete of an old replacement",
			[]string{stepOf("delete-replaced", old)},
			[]string{`delete "" false "": /inputs/a value>absent`},
		},
		{
			"a second delete with the same URN",
			[]string{stepOf("replace", states), stepOf("delete-replaced", old), stepOf("delete-replaced", old)},
			[]string{`replace "" false "": /inputs/a value>value`, `delete "" false "": /inputs/a value>absent`},
		},
		{
			"a state that the CLI could not write",
			[]string{stepOf("create", "")},
			[]string{`create "" false "":  absent>maskedunclassified`},
		},
		{
			"an old state that the CLI could not write",
			[]string{stepOf("delete", "")},
			[]string{`delete "" false "":  maskedunclassified>absent`},
		},
		{
			"the delete of another real resource beside a replacement",
			[]string{
				stepOf("replace", states),
				stepOf("delete-replaced", `,"oldState":{"id":"old","delete":true,"inputs":{"a":1}}`),
			},
			[]string{`replace "" false "": /inputs/a value>value`, `delete "" false "": /inputs/a value>absent`},
		},
		{
			"a quiet step with no states",
			[]string{stepOf("same", "")},
			[]string{`unknown "" false "same":  maskedunclassified>maskedunclassified`},
		},
		{
			"a quiet step with a secret",
			[]string{stepOf("same", `,"oldState":{"inputs":{"a":"[secret]"}},"newState":{"inputs":{"a":"[secret]"}}`)},
			nil,
		},
		{
			"a refresh that finds other outputs",
			[]string{stepOf("refresh", `,"oldState":{"outputs":{"a":1}},"newState":{"outputs":{"a":2}}`)},
			[]string{`unknown "" false "refresh":`},
		},
		{
			"an import with the ID of the real resource",
			[]string{stepOf("import", `,"newState":{"importID":"vpc-1"}`)},
			[]string{`import "" true "": /importID absent>value`},
		},
		{
			"a new provider version, and options that are empty",
			[]string{stepOf("same", `,"oldState":{"provider":"urn:p::p::1"},"newState":{"provider":"urn:p::p::2",`+
				`"protect":false,"ignoreChanges":[],"customTimeouts":{},"deletedWith":""}`)},
			nil,
		},
		{
			"a reference with no ID",
			[]string{createOf(`{"a":{"` + sigKey + `":"5cf8f73096256a8f31e491e813e4eb8e","id":""}}`)},
			[]string{`create "" false "": /inputs/a/id absent>unknown /inputs/a/` + sigKey + ` absent>value`},
		},
		{
			"an unknown number and an unknown key",
			[]string{createOf(`{"a":"3eeb2bf0-c639-47a8-9e75-3b44932eb421","b":{"` + computed + `":1}}`)},
			[]string{`create "" false "": /inputs/a absent>unknown /inputs/b absent>unknown`},
		},
		{"an operation of a later version", []string{stepOf("teleport", "")}, []string{`unknown "" false "teleport":`}},
		{"an operation with control characters", []string{stepOf(`x\u001b[2J`, "")}, []string{`unknown "" false "":`}},
		{
			"an unknown value in a text and in a secret",
			[]string{
				createOf(
					`{"a":"http://` + computed + `/x","b":{"` + sigKey + `":"` + secretSig + `","plaintext":["` + computed + `"]}}`,
				),
			},
			[]string{`create "" false "": /inputs/a absent>unknown /inputs/b absent>unknownsensitive`},
		},
		{
			"an asset",
			[]string{createOf(`{"a":{"` + sigKey + `":"c44067f5952c0a294b673a41bacd8c17","hash":"x"}}`)},
			[]string{`create "" false "": /inputs/a/` + sigKey + ` absent>value /inputs/a/hash absent>value`},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := render(t, previewWith(tc.steps...))
			if strings.Join(got, "\n") != strings.Join(tc.want, "\n") {
				t.Errorf("changes:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}

// TestSummaryUnknownSecret checks that a secret with an unknown value says
// whether the preview holds a part of it.
func TestSummaryUnknownSecret(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		input  string
		reason plansummary.MaskReason
		hidden bool
	}{
		"a secret that is unknown in full": {
			`{"` + sigKey + `":"` + secretSig + `","value":"` + computed + `"}`, plansummary.MaskSensitive, false,
		},
		"a secret with one unknown part": {
			`{"` + sigKey + `":"` + secretSig + `","value":{"user":"zq-user","id":"` + computed + `"}}`,
			plansummary.MaskSensitive, true,
		},
		"a signature that the reader does not know": {
			`{"` + sigKey + `":"0000","value":"` + computed + `"}`, plansummary.MaskUnclassified, false,
		},
		"a signature that the reader does not know, with a value": {
			`{"` + sigKey + `":"0000","user":"zq-user","value":"` + computed + `"}`, plansummary.MaskUnclassified, true,
		},
		"a signature that is unknown, with a value": {
			`{"` + sigKey + `":"` + computed + `","user":"zq-user"}`, plansummary.MaskUnclassified, true,
		},
		"a secret with an unknown text under another key": {
			`{"` + sigKey + `":"` + secretSig + `","plaintext":"` + computed + `"}`, plansummary.MaskSensitive, false,
		},
	} {
		body := previewWith(createOf(`{"a":` + tc.input + `}`))

		summary, err := pulumiplan.SummaryReader{}.Summarize(t.Context(), bytes.NewReader(body))
		if err != nil || len(summary.Changes) != 1 || len(summary.Changes[0].Values) != 1 {
			t.Errorf("%s: %+v, %v; want one value", name, summary, err)

			continue
		}

		got := summary.Changes[0].Values[0].After
		if got.State() != plansummary.ValueUnknown || got.Reason() != tc.reason || got.HiddenPart() != tc.hidden ||
			got.JSON() != nil {
			t.Errorf("%s: after = %s %q, hidden part %t, content %s; want unknown %q, %t and no content",
				name, got.State(), got.Reason(), got.HiddenPart(), got.JSON(), tc.reason, tc.hidden)
		}
	}
}

// TestUnknownPartWithNoMask checks a text that becomes a value with an unknown
// part, in the summary and in the reveal. Nothing is masked. Both say whether
// the preview holds a part of the value. A signature is a constant of Pulumi and
// no part of the value.
func TestUnknownPartWithNoMask(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		input  string
		hidden bool
	}{
		"an object with a known field": {`{"user":"zq-user","id":"` + computed + `"}`, true},
		"an object with only a null":   {`{"user":null,"id":"` + computed + `"}`, false},
		"an asset that is unknown in full": {
			`{"` + sigKey + `":"c44067f5952c0a294b673a41bacd8c17","text":"` + computed + `"}`, false,
		},
		"an asset with a known part": {
			`{"` + sigKey + `":"c44067f5952c0a294b673a41bacd8c17","path":"zq-path","text":"` + computed + `"}`, true,
		},
		"a reference with no ID": {`{"` + sigKey + `":"5cf8f73096256a8f31e491e813e4eb8e","id":""}`, false},
	} {
		body := previewWith(stepOf("update", `,"oldState":{"type":"r","inputs":{"a":"zq-old"}},`+
			`"newState":{"type":"r","inputs":{"a":`+tc.input+`}}`))

		for reader, read := range map[string]func(context.Context, io.Reader) (plansummary.UnitSummary, error){
			"summary": pulumiplan.SummaryReader{}.Summarize, "reveal": pulumiplan.SummaryRevealer{}.Reveal,
		} {
			summary, err := read(t.Context(), bytes.NewReader(body))
			if err != nil || len(summary.Changes) != 1 || len(summary.Changes[0].Values) != 1 {
				t.Errorf("%s, %s: %+v, %v; want one value", name, reader, summary, err)

				continue
			}

			got := summary.Changes[0].Values[0].After
			if got.State() != plansummary.ValueUnknown || got.Reason() != "" || got.HiddenPart() != tc.hidden ||
				got.JSON() != nil {
				t.Errorf("%s, %s: after = %s %q, hidden part %t, content %s; want unknown, no reason, %t, no content",
					name, reader, got.State(), got.Reason(), got.HiddenPart(), got.JSON(), tc.hidden)
			}
		}
	}
}

// TestRevealOddSignature checks the reveal of an object with a signature that is
// no constant of Pulumi. An unknown signature leaves the object open, and the
// text that Pulumi writes for a secret stays masked. The reveal shows neither
// text.
func TestRevealOddSignature(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		signature string
		state     plansummary.ValueState
		reason    plansummary.MaskReason
		hidden    bool
	}{
		"unknown":           {computed, plansummary.ValueUnknown, "", true},
		"a text for secret": {"[secret]", plansummary.ValueMasked, plansummary.MaskNotStored, false},
	} {
		body := previewWith(stepOf("update", `,"oldState":{"type":"r","inputs":{"a":"zq-old"}},`+
			`"newState":{"type":"r","inputs":{"a":{"`+sigKey+`":"`+tc.signature+`","user":"zq-user"}}}`))

		summary, err := pulumiplan.SummaryRevealer{}.Reveal(t.Context(), bytes.NewReader(body))
		if err != nil || len(summary.Changes) != 1 || len(summary.Changes[0].Values) != 1 {
			t.Errorf("%s: Reveal = %+v, %v; want one value", name, summary, err)

			continue
		}

		got := summary.Changes[0].Values[0].After
		if got.State() != tc.state || got.Reason() != tc.reason || got.HiddenPart() != tc.hidden || got.JSON() != nil {
			t.Errorf("%s: after = %s %q, hidden part %t, content %s; want %s %q, %t and no content",
				name, got.State(), got.Reason(), got.HiddenPart(), got.JSON(), tc.state, tc.reason, tc.hidden)
		}
	}
}

// TestSummaryMaskedPartOfAnUnknownValue checks an object with an unknown field
// beside a field that the reader masks. The summary says that the preview holds a
// part of the object only when the masked field has a content.
func TestSummaryMaskedPartOfAnUnknownValue(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		field  string
		hidden bool
	}{
		"a secret with no content":             {`{"` + sigKey + `":"` + secretSig + `"}`, false},
		"a secret with a null":                 {`{"` + sigKey + `":"` + secretSig + `","value":null}`, false},
		"a secret whose value Pulumi left out": {`{"` + sigKey + `":"` + secretSig + `","value":"[secret]"}`, false},
		"an unknown signature, an empty value": {`{"` + sigKey + `":"0000","value":{}}`, false},
		"a secret with a content":              {`{"` + sigKey + `":"` + secretSig + `","value":"zq-user"}`, true},
		"a signature that is no text":          {`{"` + sigKey + `":7}`, true},
	} {
		body := previewWith(stepOf("update", `,"oldState":{"type":"r","inputs":{"a":"zq-old"}},`+
			`"newState":{"type":"r","inputs":{"a":{"p":`+tc.field+`,"id":"`+computed+`"}}}`))

		summary, err := pulumiplan.SummaryReader{}.Summarize(t.Context(), bytes.NewReader(body))
		if err != nil || len(summary.Changes) != 1 || len(summary.Changes[0].Values) != 1 {
			t.Errorf("%s: %+v, %v; want one value", name, summary, err)

			continue
		}

		got := summary.Changes[0].Values[0].After
		if got.State() != plansummary.ValueUnknown || got.Reason() == "" || got.HiddenPart() != tc.hidden ||
			got.JSON() != nil {
			t.Errorf("%s: after = %s %q, hidden part %t, content %s; want unknown, a reason, %t and no content",
				name, got.State(), got.Reason(), got.HiddenPart(), got.JSON(), tc.hidden)
		}
	}
}

// TestNestedSignaturesTakeLinearTime checks that the summary and the reveal read
// each part of a preview one time. A reader that reads a signature two times
// doubles its work at each level, and needs many seconds for this small preview.
func TestNestedSignaturesTakeLinearTime(t *testing.T) {
	t.Parallel()

	const (
		levels = 22
		limit  = 5 * time.Second
	)

	value := strings.Repeat(`{"`+sigKey+`":`, levels) + "7" + strings.Repeat("}", levels)
	body := previewWith(createOf(`{"a":` + value + `}`))

	for reader, read := range map[string]func(context.Context, io.Reader) (plansummary.UnitSummary, error){
		"summary": pulumiplan.SummaryReader{}.Summarize, "reveal": pulumiplan.SummaryRevealer{}.Reveal,
	} {
		start := time.Now()

		if _, err := read(t.Context(), bytes.NewReader(body)); err != nil {
			t.Errorf("%s: %v", reader, err)
		}

		if took := time.Since(start); took > limit {
			t.Errorf("%s of a preview of %d bytes took %s, want less than %s", reader, len(body), took, limit)
		}
	}
}

// TestSummaryKnownSecret checks that a secret that the preview holds in full is
// masked and not unknown.
func TestSummaryKnownSecret(t *testing.T) {
	t.Parallel()

	got := render(t, previewWith(createOf(`{"a":{"`+sigKey+`":"`+secretSig+`","value":"hunter-two"}}`)))
	if want := `create "" false "": /inputs/a absent>maskedsensitive`; len(got) != 1 || got[0] != want {
		t.Errorf("changes = %q, want %q", got, want)
	}
}

// TestUnknownWithAReasonHidesBothSides checks that no side shows its value
// beside an unknown side with a reason. A client can refuse such a pair.
func TestUnknownWithAReasonHidesBothSides(t *testing.T) {
	t.Parallel()

	states := `,"oldState":{"type":"r","inputs":{"a":"plain","b":"[secret]"}},"newState":{"type":"r","inputs":{` +
		`"a":{"` + sigKey + `":"` + secretSig + `","value":"` + computed + `"},"b":{"id":"` + computed + `","user":"zq-user"}}}`

	got := render(t, previewWith(stepOf("update", states)))
	want := `update "" false "": /inputs/a maskedsensitive>unknownsensitive /inputs/b maskednot-stored>unknownsensitive`

	if len(got) != 1 || got[0] != want {
		t.Errorf("changes = %q, want %q", got, want)
	}
}
