package expr_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/expr"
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

			paths, err := newEvaluator(t).Reads(source)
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
		if _, err := newEvaluator(t).Reads(source); !errors.Is(err, want) {
			t.Errorf("reads of %.30q = %v, want %v", source, err, want)
		}
	}
}

// TestCheckRefuses proves that Check refuses what Eval refuses for each value, and
// that it accepts a source whose values are not there yet.
func TestCheckRefuses(t *testing.T) {
	t.Parallel()

	for source, want := range map[string]error{
		`values.a + 1`:                    nil,
		`values.context`:                  nil,
		`"context"`:                       nil,
		``:                                profile.ErrLimit,
		`values.a + context.access`:       profile.ErrReference,
		`providers.a`:                     profile.ErrReference,
		`values.a + rotators`:             profile.ErrReference,
		`upper(foo.x)`:                    profile.ErrReference,
		`values.a + upper`:                profile.ErrReference,
		`filter(values.a, # > 1)`:         nil,
		`"a" + upper(values.a)`:           nil,
		`"a" + trimPrefix(values.a, "b")`: nil,
		`upper(values.a contains "b" ? "c" : "d")`:      nil,
		`upper(values.a matches "b" ? "c" : "d")`:       nil,
		`values.a + nosuch(values.b)`:                   profile.ErrReference,
		`upper(nosuch(values.a))`:                       profile.ErrReference,
		`values.a + now()`:                              profile.ErrReference,
		`values.a + values.b.foo()`:                     profile.ErrReference,
		`nosuch(values.a)`:                              profile.ErrReference,
		`upper(values.a, 1)`:                            profile.ErrReference,
		`now()`:                                         profile.ErrReference,
		`values.a matches "("`:                          profile.ErrReference,
		`upper(values.a.b)`:                             nil,
		`$env["values"].a`:                              profile.ErrReference,
		strings.Repeat("a", selfservice.MaxExprBytes+1): profile.ErrLimit,
	} {
		if err := newEvaluator(t).Check(t.Context(), source); !errors.Is(err, want) {
			t.Errorf("check of %.30q = %v, want %v", source, err, want)
		}
	}
}

// TestCheckHasATimeLimit proves that a source whose compile takes too long gives the
// error of an expression that did not finish, and that an ended request does too.
func TestCheckHasATimeLimit(t *testing.T) {
	t.Parallel()

	costly := `values.a matches "` + strings.Repeat("(b{1000})", 300) + `"`

	eval, err := expr.NewWithTimeout(expr.NewLimiter(), time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}

	if err := eval.Check(t.Context(), costly); !errors.Is(err, profile.ErrUnfinished) {
		t.Errorf("check of a costly pattern = %v, want ErrUnfinished", err)
	}

	ended, cancel := context.WithCancel(t.Context())
	cancel()

	if err := newEvaluator(t).Check(ended, `values.a`); !errors.Is(err, profile.ErrUnfinished) {
		t.Errorf("check in an ended request = %v, want ErrUnfinished", err)
	}
}
