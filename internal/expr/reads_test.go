package expr_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/profile"
)

// TestReads checks the paths that Reads finds. A path that is too short gives
// a mark too many, a path that is missing loses a mark: each row that hides a
// read from a scan of the text must still name it.
func TestReads(t *testing.T) {
	t.Parallel()

	for source, want := range map[string][]string{
		`1 + 2`:                               {},
		`"values.a"`:                          {},
		"`values.a`":                          {},
		`values`:                              {""},
		`values.a.b`:                          {"a.b"},
		`values["a"]['b']`:                    {"a.b"},
		`values . a`:                          {"a"},
		`values/* " */.a`:                     {"a"},
		"`\\` + values.a + `\\`":              {"a"},
		`values.a[values.b]`:                  {"a", "b"},
		`values.a["x" + "y"].c`:               {"a"},
		`values.a[0].c`:                       {"a"},
		`values.a?.b`:                         {"a"},
		`values?.a`:                           {""},
		`get(values, "a")`:                    {""},
		`(values).a`:                          {"a"},
		`(true ? values.a : values.b).c`:      {"a", "b"},
		`map(values.list, {#.x + values.y})`:  {"list", "y"},
		`{"k": values.a, "l": [values["b"]]}`: {"a", "b"},
	} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()

			paths, err := newValueEvaluator(t).Reads(source)
			if err != nil {
				t.Fatalf("reads: %v", err)
			}

			got := make([]string, 0, len(paths))
			for _, path := range paths {
				got = append(got, strings.Join(path, "."))
			}

			slices.Sort(got)

			if !slices.Equal(got, want) {
				t.Errorf("reads = %q, want %q", got, want)
			}
		})
	}
}

// TestReadsRefuses checks that a source that Reads cannot follow fails: an
// open that went on would lose a mark.
func TestReadsRefuses(t *testing.T) {
	t.Parallel()

	for source, want := range map[string]error{
		"":                       profile.ErrLimit,
		`values.`:                profile.ErrReference,
		`$env["values"].a`:       profile.ErrReference,
		"/* \" */ $env /* \" */": profile.ErrReference,
		strings.Repeat("a", selfservice.MaxExprBytes+1):     profile.ErrLimit,
		"values" + strings.Repeat(".a", profile.MaxDepth+1): profile.ErrLimit,
	} {
		if _, err := newValueEvaluator(t).Reads(source); !errors.Is(err, want) {
			t.Errorf("reads of %.30q = %v, want %v", source, err, want)
		}
	}
}
