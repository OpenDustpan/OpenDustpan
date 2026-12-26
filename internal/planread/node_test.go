package planread_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/planread"
	"opendustpan.org/opendustpan/internal/plansummary"
)

// secretText is the value that no output may hold.
const secretText = "hunter-two"

type fields = map[string]*planread.Node

// render returns each listed value as "path: before -> after".
func render(v planread.Values) string {
	side := func(p plansummary.PlanValue) string {
		switch p.State() {
		case plansummary.ValueShown:
			return string(p.JSON())
		case plansummary.ValueMasked:
			return "masked:" + string(p.Reason())
		case plansummary.ValueOmitted:
			return fmt.Sprintf("omitted:%d", p.Size())
		case plansummary.ValueUnknown, plansummary.ValueAbsent:
			return string(p.State())
		}

		return "?"
	}

	lines := make([]string, 0, len(v.List))
	for i := range v.List {
		c := &v.List[i]
		lines = append(lines, c.Path+": "+side(c.Before)+" -> "+side(c.After))
	}

	return strings.Join(lines, "\n")
}

func TestCompare(t *testing.T) {
	t.Parallel()

	text := func(s string) *planread.Node { return planread.Scalar(s) }
	secret := func(s string) *planread.Node { return planread.Masked(plansummary.MaskSensitive, s) }

	var nobody planread.Node

	cases := []struct {
		name          string
		before, after *planread.Node
		want          string
	}{
		{"equal values", planread.Object(fields{"a": text("x")}), planread.Object(fields{"a": text("x")}), ""},
		{
			"a changed value, with an escaped path",
			planread.Object(fields{"a/b~c": text("x")}), planread.Object(fields{"a/b~c": text("y")}),
			`/a~1b~0c: "x" -> "y"`,
		},
		{
			"a create lists each value and no null",
			planread.Absent(),
			planread.Object(
				fields{"a": text("x"), "b": planread.Scalar(nil), "c": planread.List([]*planread.Node{text("y")})},
			),
			"/a: absent -> \"x\"\n/c/0: absent -> \"y\"",
		},
		{
			"an unknown value comes first",
			planread.Object(
				fields{"a": text("x"), "z": text("x")},
			),
			planread.Object(fields{"a": text("y"), "z": planread.Unknown(1)}),
			"/z: \"x\" -> unknown\n/a: \"x\" -> \"y\"",
		},
		{
			"an equal unknown value is listed",
			planread.Object(fields{"a": planread.Unknown(1)}), planread.Object(fields{"a": planread.Unknown(1)}),
			"/a: unknown -> unknown",
		},
		{
			"a changed secret",
			planread.Object(fields{"a": secret(secretText)}),
			planread.Object(fields{"a": secret("other")}),
			"/a: masked:sensitive -> masked:sensitive",
		},
		{
			"an equal secret",
			planread.Object(fields{"a": secret(secretText)}),
			planread.Object(fields{"a": secret(secretText)}),
			"",
		},
		{
			"a mask on the side after masks the side before",
			planread.Object(fields{"a": text(secretText)}), planread.Object(fields{"a": secret("other")}),
			"/a: masked:sensitive -> masked:sensitive",
		},
		{
			"a mask on the side before masks the side after",
			planread.Object(fields{"a": secret("other")}), planread.Object(fields{"a": text(secretText)}),
			"/a: masked:sensitive -> masked:sensitive",
		},
		{
			"a sensitive unknown value masks the side before",
			planread.Object(fields{"a": text(secretText)}), planread.Object(fields{"a": planread.SensitiveUnknown(1)}),
			"/a: masked:sensitive -> unknown",
		},
		{
			"a masked object hides its keys",
			planread.Object(fields{"a": planread.Object(fields{secretText: text("x")})}),
			planread.Object(fields{"a": secret("other")}),
			"/a: masked:sensitive -> masked:sensitive",
		},
		{
			"a secret in a value of another shape",
			planread.Object(fields{"a": text("x")}),
			planread.Object(
				fields{"a": planread.Object(fields{"b": planread.List([]*planread.Node{secret(secretText)})})},
			),
			"/a: masked:sensitive -> masked:sensitive",
		},
		{
			"a value that the tool did not store is listed, also when both sides are equal",
			planread.Object(fields{"a": planread.Masked(plansummary.MaskNotStored, nil)}),
			planread.Object(fields{"a": planread.Masked(plansummary.MaskNotStored, nil)}),
			"/a: masked:not-stored -> masked:not-stored",
		},
		{
			"a node that nobody classified",
			planread.Absent(),
			planread.Object(fields{"a": &nobody}),
			"/a: absent -> masked:unclassified",
		},
		{
			"a masked value that the reader could not read",
			planread.Absent(), planread.Masked(plansummary.MaskUnclassified, nil),
			": absent -> masked:unclassified",
		},
		{
			"a list that gets a null",
			planread.Object(fields{"a": planread.List(nil)}),
			planread.Object(fields{"a": planread.List([]*planread.Node{planread.Absent()})}),
			"/a: [] -> [null]",
		},
		{
			"an object that gets only nulls",
			planread.Object(fields{"a": planread.Absent()}),
			planread.Object(fields{"a": planread.Object(fields{"b": planread.Absent()})}),
			`/a: absent -> {"b":null}`,
		},
		{
			"two sides that the plan should hold", planread.Unreadable(), planread.Unreadable(),
			": masked:unclassified -> masked:unclassified",
		},
		{
			"characters of HTML", planread.Absent(), text("<a>&"), `: absent -> "<a>&"`,
		},
		{
			"a long value", planread.Absent(), text(strings.Repeat("x", planread.MaxShown)),
			fmt.Sprintf(": absent -> omitted:%d", planread.MaxShown+2),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := planread.Compare(tc.before, tc.after)
			if text := render(got); text != tc.want {
				t.Errorf("Compare lists\n%s\nwant\n%s", text, tc.want)
			}

			if strings.Contains(fmt.Sprintf("%+v", got), secretText) {
				t.Errorf("the result holds the secret: %+v", got)
			}
		})
	}
}

func TestCompareCountsBeforeTheLimit(t *testing.T) {
	t.Parallel()

	after := fields{"zz": planread.Unknown(1)}
	for i := range 300 {
		after[fmt.Sprintf("a%03d", i)] = planread.Scalar(json.Number("1"))
	}

	got := planread.Compare(planread.Absent(), planread.Object(after))
	if len(got.List) != planread.MaxValues || got.Unknown != 1 || got.Omitted != 101 {
		t.Fatalf(
			"Compare = %d values, %d unknown, %d omitted; want 200, 1, 101",
			len(got.List),
			got.Unknown,
			got.Omitted,
		)
	}

	if got.List[0].Path != "/zz" {
		t.Errorf("the first value is %s; want the unknown one", got.List[0].Path)
	}
}

// TestCompareListsWhatThePlanDoesNotTell checks that the limit does not hide a
// value that can be unknown behind the values that the plan does tell.
func TestCompareListsWhatThePlanDoesNotTell(t *testing.T) {
	t.Parallel()

	before, after := map[string]*planread.Node{}, map[string]*planread.Node{}

	for i := range planread.MaxValues + 50 {
		key := fmt.Sprintf("a%03d", i)
		before[key], after[key] = planread.Scalar("old"), planread.Scalar("new")
	}

	before["secret"] = planread.Masked(plansummary.MaskNotStored, "[secret]")
	after["secret"] = planread.Masked(plansummary.MaskNotStored, "[secret]")
	after["zz-open"] = planread.Unknown(1)

	got := planread.Compare(planread.Object(before), planread.Object(after))
	if len(got.List) != planread.MaxValues || got.List[0].Path != "/zz-open" || got.List[1].Path != "/secret" ||
		got.Omitted != 52 {
		t.Errorf("first paths %q and %q, %d omitted; want the open value, the secret and 52",
			got.List[0].Path, got.List[1].Path, got.Omitted)
	}
}

func TestCompareCountsUnknownValuesAboveTheLimit(t *testing.T) {
	t.Parallel()

	items := make([]*planread.Node, 250)
	for i := range items {
		items[i] = planread.Unknown(1)
	}

	got := planread.Compare(planread.Absent(), planread.List(items))
	if len(got.List) != planread.MaxValues || got.Unknown != 250 || got.Omitted != 50 {
		t.Errorf(
			"Compare = %d values, %d unknown, %d omitted; want 200, 250, 50",
			len(got.List),
			got.Unknown,
			got.Omitted,
		)
	}
}

// TestCompareDeepValue checks that a value below the last listed path still
// masks and still counts as unknown.
func TestCompareDeepValue(t *testing.T) {
	t.Parallel()

	nest := func(leaf *planread.Node) *planread.Node {
		for range 60 {
			leaf = planread.Object(fields{"n": leaf})
		}

		return leaf
	}

	masked := planread.Compare(planread.Absent(), nest(planread.Masked(plansummary.MaskSensitive, secretText)))
	if len(masked.List) != 1 || masked.List[0].After.State() != plansummary.ValueMasked {
		t.Errorf("a deep secret = %s; want one masked value", render(masked))
	}

	open := planread.Compare(planread.Absent(), nest(planread.Unknown(1)))
	if open.Unknown != 1 || open.List[0].After.State() != plansummary.ValueUnknown {
		t.Errorf("a deep unknown value = %s; want one unknown value", render(open))
	}
}

func TestCompareLongKey(t *testing.T) {
	t.Parallel()

	key := strings.Repeat("k", 2000)

	got := planread.Compare(
		planread.Absent(),
		planread.Object(fields{"a": planread.Object(fields{key: planread.Scalar("x")})}),
	)
	if len(got.List) != 1 || got.List[0].Path != "/a" {
		t.Errorf("Compare lists %d values; want one at /a", len(got.List))
	}
}

// TestCompareCountsEachUnknownValueOfOnePath checks a value that Compare lists
// as one, because a key in it is too long for a path.
func TestCompareCountsEachUnknownValueOfOnePath(t *testing.T) {
	t.Parallel()

	got := planread.Compare(planread.Absent(), planread.Object(fields{
		strings.Repeat("k", 2000): planread.Unknown(1), "b": planread.SensitiveUnknown(2),
	}))
	if len(got.List) != 1 || got.Unknown != 3 || !got.Differs {
		t.Errorf("Compare = %d values, %d unknown; want 1 and 3", len(got.List), got.Unknown)
	}
}

// TestCompareDiffers checks that a value for which the plan does not tell is no
// difference.
func TestCompareDiffers(t *testing.T) {
	t.Parallel()

	stored := func() *planread.Node {
		return planread.Object(fields{"a": planread.Masked(plansummary.MaskNotStored, "x"), "b": planread.Scalar("y")})
	}

	if got := planread.Compare(stored(), stored()); got.Differs || len(got.List) != 1 {
		t.Errorf("two equal sides = %+v; want one listed value and no difference", got)
	}

	if got := planread.Compare(planread.Unreadable(), planread.Unreadable()); !got.Differs {
		t.Error("two sides that the plan does not hold are no difference")
	}
}

// TestDigests checks that values that look alike have other digests.
func TestDigests(t *testing.T) {
	t.Parallel()

	seen := map[planread.Digest]string{}

	for _, text := range []string{
		`null`, `true`, `"true"`, `1`, `"1"`, `1.0`, `""`, `[]`, `{}`, `[null]`, `["a","b"]`, `["ab"]`, `[["a"],"b"]`,
		`{"a":"b"}`, `{"a":null}`, `{"ab":""}`, `{"a":{"b":1}}`, `{"a":1,"b":1}`,
	} {
		value, err := planread.Value(json.RawMessage(text), "a value")
		if err != nil {
			t.Fatal(err)
		}

		digest := planread.DigestOf(value)
		if other, ok := seen[digest]; ok {
			t.Errorf("%s and %s have one digest", text, other)
		}

		seen[digest] = text
	}

	nested := planread.Object(fields{"a": planread.List([]*planread.Node{
		planread.Masked(plansummary.MaskSensitive, "x"), planread.Scalar(json.Number("1")), planread.Absent(),
	})})
	if nested.Digest() != planread.DigestOf(map[string]any{"a": []any{"x", json.Number("1"), nil}}) {
		t.Error("the digest of a node is not the digest of its value")
	}
}

func TestHidden(t *testing.T) {
	t.Parallel()

	value := map[string]any{"a": []any{"secret-text"}}
	plain := planread.Object(fields{"a": planread.List([]*planread.Node{planread.Scalar("secret-text")})})

	got := planread.Compare(planread.Masked(plansummary.MaskSensitive, value), plain.Hidden())
	if got.Differs || len(got.List) != 0 {
		t.Errorf("Hidden is another value than the masked one: %+v", got)
	}

	got = planread.Compare(planread.Absent(), plain.Hidden())
	if len(got.List) != 1 || got.List[0].After.State() != plansummary.ValueMasked || got.List[0].Path != "" {
		t.Errorf("Hidden = %+v, want one masked value", got.List)
	}

	open := planread.Object(fields{"a": planread.Unknown(2), "b": planread.Scalar("secret-text")}).Hidden()
	if got = planread.Compare(planread.Absent(), open); got.Unknown != 2 {
		t.Errorf("Hidden has %d unknown values, want 2", got.Unknown)
	}
}

// TestCompareMaskedUnknown checks which reason an unknown value has and whether
// it says that the plan holds a part of it.
func TestCompareMaskedUnknown(t *testing.T) {
	t.Parallel()

	partly := planread.Object(fields{"a": planread.Unknown(1), "b": planread.Scalar("secret-text")})

	for name, tc := range map[string]struct {
		before, after *planread.Node
		reason        plansummary.MaskReason
		hidden        bool
	}{
		"not masked":          {planread.Scalar("x"), planread.Unknown(1), "", false},
		"a part with no mask": {planread.Scalar("x"), partly, "", true},
		"only a null with no mask": {
			planread.Scalar("x"), planread.Object(fields{"a": planread.Unknown(1), "b": planread.Absent()}), "", false,
		},
		"sensitive":           {planread.Scalar("x"), planread.SensitiveUnknown(1), plansummary.MaskSensitive, false},
		"hidden with a part":  {planread.Absent(), partly.Hidden(), plansummary.MaskSensitive, true},
		"hidden two times":    {planread.Absent(), partly.Hidden().Hidden(), plansummary.MaskSensitive, true},
		"hidden with no part": {planread.Absent(), planread.Unknown(1).Hidden(), plansummary.MaskSensitive, false},
		"hidden with only a null": {
			planread.Absent(), planread.Object(fields{"a": planread.Unknown(1), "b": planread.Absent()}).Hidden(),
			plansummary.MaskSensitive, false,
		},
		"beside a list of unknown values": {
			planread.Masked(plansummary.MaskSensitive, "x"), planread.List([]*planread.Node{planread.Unknown(1)}),
			plansummary.MaskSensitive, false,
		},
		"its own reason first": {
			planread.SensitiveUnknown(1), planread.MaskedUnknown(plansummary.MaskUnclassified, 1, true),
			plansummary.MaskUnclassified, true,
		},
		"a masked part": {
			planread.Absent(), planread.Object(fields{
				"a": planread.Unknown(1), "b": planread.Masked(plansummary.MaskSensitive, "x"),
			}).Hidden(),
			plansummary.MaskSensitive, true,
		},
		"a masked part that is empty": {
			planread.Absent(), planread.Object(fields{
				"a": planread.Unknown(1),
				"b": planread.Masked(plansummary.MaskSensitive, map[string]any{"c": []any{nil}}),
			}).Hidden(),
			plansummary.MaskSensitive, false,
		},
		"a part that is not stored": {
			planread.Absent(), planread.Object(fields{
				"a": planread.Unknown(1), "b": planread.Masked(plansummary.MaskNotStored, "x"),
			}).Hidden(),
			plansummary.MaskSensitive, false,
		},
		"beside a masked value": {planread.Masked(plansummary.MaskSensitive, "x"), partly, plansummary.MaskSensitive, true},
		"beside a value that is not stored": {
			planread.Masked(plansummary.MaskNotStored, "x"), planread.Unknown(1), plansummary.MaskSensitive, false,
		},
		"a part that is not classified": {
			planread.Absent(), planread.MaskedUnknown(plansummary.MaskUnclassified, 1, true), plansummary.MaskUnclassified, true,
		},
	} {
		got := planread.Compare(tc.before, tc.after)
		if len(got.List) != 1 {
			t.Errorf("%s: %d values, want 1", name, len(got.List))

			continue
		}

		after := got.List[0].After
		if after.State() != plansummary.ValueUnknown || after.Reason() != tc.reason ||
			after.HiddenPart() != tc.hidden || after.JSON() != nil {
			t.Errorf("%s: after = %s %q, hidden part %t, content %s; want unknown %q, %t and no content",
				name, after.State(), after.Reason(), after.HiddenPart(), after.JSON(), tc.reason, tc.hidden)
		}
	}
}
