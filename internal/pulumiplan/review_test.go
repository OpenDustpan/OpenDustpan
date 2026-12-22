package pulumiplan_test

import (
	_ "embed"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/pulumiplan"
)

// The previews of the tests below are the text of
// `pulumi preview --json --show-sames` of Pulumi 3.262.0, without the times and
// the source positions. pendingDelete and replaceSteps also have
// --show-replacement-steps, and refreshed has --refresh.
var (
	// pendingDelete is a preview with no change, on a state with an old copy of
	// a resource that an interrupted replacement left behind.
	//go:embed testdata/pending-delete.json
	pendingDelete []byte
	// quiet has a resource whose provider finds no difference, with an input
	// that changes and an input that is not known.
	//go:embed testdata/quiet.json
	quiet []byte
	// options changes only options of resources, and adds a provider.
	//go:embed testdata/options.json
	options []byte
	// replaceSteps replaces a resource that has an old copy.
	//go:embed testdata/replace-steps.json
	replaceSteps []byte
	//go:embed testdata/refresh.json
	refreshed []byte
)

func TestRealPreviewsHideNoChange(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		body []byte
		want []string
		// count is the count of the changes, when want does not name each one.
		count int
	}{
		"an old copy that waits for its delete": {pendingDelete, []string{"delete a pending-old"}, 0},
		"a provider that finds no difference": {
			quiet, []string{"unknown quiet same /inputs/dep:unknown /inputs/v:value"}, 3,
		},
		"options":                    {options, []string{"unknown a same /protect:value /retainOnDelete:value", "unknown b same", "create prov"}, 0},
		"a refresh with no drift":    {refreshed, nil, 0},
		"the steps of a replacement": {replaceSteps, []string{"replace a", "replace b", "delete a pending-old"}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := names(t, tc.body)
			t.Log("\n" + strings.Join(got, "\n"))

			for _, want := range tc.want {
				if !slices.ContainsFunc(got, func(line string) bool { return containsWords(line, want) }) {
					t.Errorf("no change with %q", want)
				}
			}

			if len(got) != max(len(tc.want), tc.count) {
				t.Errorf("%d changes, want %d", len(got), max(len(tc.want), tc.count))
			}
		})
	}
}

// containsWords reports whether line holds each word of want.
func containsWords(line, want string) bool {
	for word := range strings.FieldsSeq(want) {
		if !strings.Contains(" "+line+" ", " "+word+" ") {
			return false
		}
	}

	return true
}

// names returns each change as its kind, its name, its deposed key, its tool
// action and the state of each value.
func names(t *testing.T, body []byte) []string {
	t.Helper()

	summary, err := pulumiplan.SummaryReader{}.Summarize(t.Context(), strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("Summarize: %v", err)
	}

	out := make([]string, 0, len(summary.Changes))

	for i := range summary.Changes {
		c := &summary.Changes[i]
		line := []string{string(c.Kind), c.Address[strings.LastIndex(c.Address, "::")+2:], c.Deposed, c.ToolAction}

		for j := range c.Values {
			v := &c.Values[j]
			line = append(line, v.Path+":"+string(v.After.State()))
		}

		out = append(out, strings.Join(line, " "))
	}

	return out
}
