package trigger_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

func TestPathsMatch(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		pattern   string
		match, no []string
	}{
		{".", []string{"main.tf", "a/b/c.tf"}, nil},
		{"net", []string{"net", "net/main.tf", "net/a/b.tf"}, []string{"network/main.tf", "a/net/main.tf", "ne"}},
		{"net/main.tf", []string{"net/main.tf"}, []string{"net/main.tf.bak", "net/other.tf"}},
		{"net/*.tf", []string{"net/main.tf", "net/.tf"}, []string{"net/main.go", "net/a/main.tf", "main.tf"}},
		{"net/?.tf", []string{"net/a.tf", "net/é.tf"}, []string{"net/ab.tf", "net/.tf"}},
		{"modules/**", []string{"modules/a.tf", "modules/a/b.tf"}, []string{"module/a.tf", "x/modules/a.tf"}},
		{"**/*.tf", []string{"a.tf", "a/b/c.tf"}, []string{"a.go", "a/b"}},
		{"a/**/z", []string{"a/z", "a/b/c/z", "a/z/file"}, []string{"a/b", "z"}},
		{"*a*b*", []string{"xaxbx", "ab"}, []string{"ba", "a"}},
		{"Net", []string{"Net/a"}, []string{"net/a"}},
	} {
		p, err := trigger.NewPaths([]string{tt.pattern})
		if err != nil {
			t.Fatalf("NewPaths(%q): %v", tt.pattern, err)
		}

		for _, f := range tt.match {
			if !p.Match(f) {
				t.Errorf("%q does not match %q", tt.pattern, f)
			}
		}

		for _, f := range tt.no {
			if p.Match(f) {
				t.Errorf("%q matches %q", tt.pattern, f)
			}
		}
	}
}

// TestPathsMatchRefusesAHostileFile gives Match the name of a changed file that
// is not a clean path in the repository. Even the pattern of the root does not
// match it.
func TestPathsMatchRefusesAHostileFile(t *testing.T) {
	t.Parallel()

	p, err := trigger.NewPaths([]string{".", "**", "net"})
	if err != nil {
		t.Fatalf("NewPaths: %v", err)
	}

	for _, f := range []string{
		"", ".", "..", "../net/a", "/net/a", "net/../../x", "net//a", "./net/a", "net/", `net\a`, "net/\x00", "net/\xff",
	} {
		if p.Match(f) {
			t.Errorf("the paths match %q", f)
		}
	}

	if trigger.StoredPaths("").Match("net/a") {
		t.Error("a filter that nobody set matches a file")
	}
}

// TestPathsMatchIsBounded runs patterns that make a matcher with backtracking
// take exponential time. The test ends only when the work is bounded.
func TestPathsMatchIsBounded(t *testing.T) {
	t.Parallel()

	p, err := trigger.NewPaths([]string{
		strings.Repeat("**/a/", 40) + "z", strings.Repeat("*a", 100) + "z",
	})
	if err != nil {
		t.Fatalf("NewPaths: %v", err)
	}

	if p.Match(strings.Repeat("a/", 500)+"b") || p.Match(strings.Repeat("a", 5000)) {
		t.Error("the paths match a file with no z")
	}
}

func TestNewPathsRefusesABadPattern(t *testing.T) {
	t.Parallel()

	many := make([]string, trigger.MaxPaths+1)
	for i := range many {
		many[i] = "d" + strings.Repeat("x", i)
	}

	for _, tt := range []struct {
		name     string
		patterns []string
		named    string
	}{
		{"empty", []string{""}, `""`},
		{"absolute", []string{"/x"}, `"/x"`},
		{"parent", []string{"../x"}, `"../x"`},
		{"only the parent", []string{".."}, `".."`},
		{"hidden parent", []string{"a/../../x"}, `"a/../../x"`},
		{"not clean", []string{"a//b"}, `"a//b"`},
		{"slash at the end", []string{"a/"}, `"a/"`},
		{"dot at the start", []string{"./a"}, `"./a"`},
		{"backslash", []string{`a\b`}, `"a\\b"`},
		{"line break", []string{"a\nb"}, `"a\nb"`},
		{"not UTF-8", []string{"a\xff"}, `"a\xff"`},
		{"class", []string{"[ab]"}, `"[ab]"`},
		{"braces", []string{"{a,b}"}, `"{a,b}"`},
		{"negation", []string{"!a"}, `"!a"`},
		{"two stars in a segment", []string{"a**"}, `"a**"`},
		{"three stars", []string{"***"}, `"***"`},
		{"the second is bad", []string{"a", "/x"}, `"/x"`},
		{"twice", []string{"a", "a"}, `"a"`},
		{"too long", []string{strings.Repeat("a", trigger.MaxPathPatternBytes+1)}, "255"},
		{"too many", many, "64"},
	} {
		got, err := trigger.NewPaths(tt.patterns)
		if !errors.Is(err, trigger.ErrInvalid) || !strings.Contains(err.Error(), tt.named) {
			t.Errorf("%s: %v, want ErrInvalid that names %s", tt.name, err, tt.named)
		}

		if !got.IsZero() {
			t.Errorf("%s: a refused list gave the paths %q", tt.name, got.Patterns())
		}
	}
}

// TestTriggerValidateChecksStoredPaths proves the check of a stored row, which
// no constructor saw.
func TestTriggerValidateChecksStoredPaths(t *testing.T) {
	t.Parallel()

	push := schedule("s1", trigger.Frequency{Preset: "daily", Cron: ""})
	push.Kind, push.Frequency = trigger.KindReviewRequestPush, trigger.Frequency{Preset: "", Cron: ""}
	push.Paths = trigger.StoredPaths("net\nmodules/**")

	if err := push.Validate(); err != nil {
		t.Errorf("a valid filter: %v", err)
	}

	for _, text := range []string{"../x", "net\n", "\nnet", "a\na", "/x"} {
		push.Paths = trigger.StoredPaths(text)
		if err := push.Validate(); !errors.Is(err, trigger.ErrInvalid) {
			t.Errorf("the stored paths %q: %v, want ErrInvalid", text, err)
		}
	}

	daily := schedule("s1", trigger.Frequency{Preset: "daily", Cron: ""})
	daily.Paths = trigger.StoredPaths("net")

	if err := daily.Validate(); !errors.Is(err, trigger.ErrInvalid) {
		t.Errorf("a schedule with paths: %v, want ErrInvalid", err)
	}
}

func TestEffectivePaths(t *testing.T) {
	t.Parallel()

	var set, root unitsettings.Settings

	set.CodeLocation.Directory = "stacks/net"

	var own, none trigger.Trigger

	own.Paths = trigger.StoredPaths("a\nb")

	for _, tt := range []struct {
		name     string
		tr       *trigger.Trigger
		settings *unitsettings.Settings
		want     []string
		origin   unitsettings.Origin
	}{
		{"own paths win", &own, &set, []string{"a", "b"}, trigger.OriginTrigger},
		{"the directory of the unit", &none, &set, []string{"stacks/net"}, unitsettings.OriginUnit},
		{"a unit with no directory", &none, &root, []string{"."}, unitsettings.OriginBuiltIn},
		{"a unit with no settings", &none, nil, []string{"."}, unitsettings.OriginBuiltIn},
	} {
		got, origin := trigger.EffectivePaths(tt.tr, tt.settings)
		if !slices.Equal(got, tt.want) || origin != tt.origin {
			t.Errorf("%s = %q from %q, want %q from %q", tt.name, got, origin, tt.want, tt.origin)
		}
	}
}

// TestSaveRecordsThePathsInTheAuditEntry reads the audit entry of a save: it
// names each pattern, and it has an empty value for a trigger with no filter.
func TestSaveRecordsThePathsInTheAuditEntry(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		patterns []string
		want     string
	}{
		{[]string{"net", "modules/**"}, `"net", "modules/**"`},
		{[]string{"a, b"}, `"a, b"`},
		{nil, ""},
	} {
		r := newManagerRig(t)

		paths, err := trigger.NewPaths(tt.patterns)
		if err != nil {
			t.Fatalf("NewPaths(%q): %v", tt.patterns, err)
		}

		in := scheduleInput("b")
		in.Kind, in.Frequency = trigger.KindReviewRequestPush, trigger.Frequency{Preset: "", Cron: ""}
		in.Paths = paths

		if _, err := r.m.Create(t.Context(), person(ada), reqInfo(), in); err != nil {
			t.Fatalf("Create with the paths %q: %v", tt.patterns, err)
		}

		i := slices.IndexFunc(r.store.calls[0].entry.Changes, func(c audit.Change) bool { return c.Key == "paths" })
		if i < 0 || r.store.calls[0].entry.Changes[i].New != tt.want {
			t.Errorf("audit changes = %+v, want the paths %q", r.store.calls[0].entry.Changes, tt.want)
		}
	}
}

// TestWatches gives a trigger the names of changed files, with and without paths
// of its own.
func TestWatches(t *testing.T) {
	t.Parallel()

	own, err := trigger.NewPaths([]string{"modules/*.tf"})
	if err != nil {
		t.Fatalf("NewPaths: %v", err)
	}

	none := trigger.StoredPaths("")

	for _, tt := range []struct {
		paths           trigger.Paths
		directory, file string
		want            bool
	}{
		{none, "net", "net/a.tf", true},
		{none, "net", "net", true},
		{none, "net", "network/a.tf", false},
		{none, "n*t", "net/a.tf", false},
		{none, "n*t", "n*t/a.tf", true},
		{none, ".", "a.tf", true},
		{own, "net", "net/a.tf", false},
		{own, "net", "modules/a.tf", true},
		{own, "net", "modules/a\nb.tf", true},
		{none, "net", "x\xff", true},
		{none, "net", "../../etc", true},
		{own, "net", "/etc/a", true},
	} {
		tr := schedule("r1", trigger.Frequency{Preset: "", Cron: ""})
		tr.Paths = tt.paths

		if got := tr.Watches(tt.file, tt.directory); got != tt.want {
			t.Errorf("Watches(%q, %q) = %v, want %v", tt.file, tt.directory, got, tt.want)
		}
	}
}
