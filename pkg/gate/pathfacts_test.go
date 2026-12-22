package gate_test

import (
	"context"
	"errors"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/pkg/gate"
)

// pathFactsOf returns the facts of paths for sets, and fails on a refused list.
func pathFactsOf(t *testing.T, paths []string, sets ...gate.PathSet) gate.PathFacts {
	t.Helper()

	changed, err := gate.NewChangedPaths(gate.PathList{Paths: paths, Truncated: false})
	if err != nil {
		t.Fatalf("NewChangedPaths(%q) = %v", paths, err)
	}

	return gate.ComputePathFacts(t.Context(), changed, sets)
}

// TestPathSetFacts proves touches and only for each mix of matched and other
// paths.
func TestPathSetFacts(t *testing.T) {
	t.Parallel()

	acme := gate.NamespaceScope("acme")
	network := pathSet(acme, "network", "modules/net/**")
	docs := pathSet(acme, "docs", "docs/**", "*.md")

	for name, tt := range map[string]struct {
		paths         []string
		touches, only []gate.ID
	}{
		"one file of the network module": {[]string{"modules/net/main.tf"}, []gate.ID{"network"}, []gate.ID{"network"}},
		"docs only, through two globs":   {[]string{"docs/a.md", "README.md"}, []gate.ID{"docs"}, []gate.ID{"docs"}},
		"docs and network":               {[]string{"docs/a.md", "modules/net/main.tf"}, []gate.ID{"docs", "network"}, nil},
		"docs and another file":          {[]string{"docs/a.md", "main.go"}, []gate.ID{"docs"}, nil},
		"no set":                         {[]string{"main.go"}, nil, nil},
		"no changed path":                {[]string{}, nil, nil},
	} {
		got := pathFactsOf(t, tt.paths, network, docs)

		if !got.Available {
			t.Errorf("%s: the facts are not available", name)
		}

		for _, id := range []gate.ID{"network", "docs"} {
			touches, hasTouches := got.Touches[id]
			only, hasOnly := got.Only[id]

			if !hasTouches || !hasOnly || touches != slices.Contains(tt.touches, id) ||
				only != slices.Contains(tt.only, id) {
				t.Errorf("%s: %s touches %v, only %v; want %v and %v",
					name, id, touches, only, slices.Contains(tt.touches, id), slices.Contains(tt.only, id))
			}
		}
	}
}

// TestChangedPathsTruncation proves that a list that is missing, truncated, too long
// or too large gives facts that are not available and hold no entry.
func TestChangedPathsTruncation(t *testing.T) {
	t.Parallel()

	long := slices.Repeat([]string{"docs/a.md"}, gate.MaxChangedPaths+1)
	large := slices.Repeat([]string{"docs/" + strings.Repeat("a", 1024)}, gate.MaxChangedPathsBytes/1024)

	for name, tt := range map[string]struct {
		paths     []string
		truncated bool
		want      error
	}{
		"truncated at the source": {[]string{"docs/a.md"}, true, nil},
		"too many paths":          {long, false, gate.ErrLimit},
		"too many bytes":          {large, false, gate.ErrLimit},
	} {
		changed, err := gate.NewChangedPaths(gate.PathList{Paths: tt.paths, Truncated: tt.truncated})
		if !errors.Is(err, tt.want) {
			t.Errorf("%s: NewChangedPaths() = %v, want %v", name, err, tt.want)
		}

		checkNoPathFacts(t, name, changed)
	}

	checkNoPathFacts(t, "no list", gate.ChangedPaths{})

	if _, err := gate.NewChangedPaths(gate.PathList{Paths: long[1:], Truncated: false}); err != nil {
		t.Errorf("NewChangedPaths of %d paths = %v, want nil", len(long)-1, err)
	}
}

// TestPathSetFactsEndWithTheContext proves that a context that ended gives facts
// that are not available, and never the facts of a part of the paths.
func TestPathSetFactsEndWithTheContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	changed, err := gate.NewChangedPaths(gate.PathList{Paths: []string{"docs/a.md"}, Truncated: false})
	if err != nil {
		t.Fatalf("NewChangedPaths() = %v", err)
	}

	sets := []gate.PathSet{pathSet(gate.NamespaceScope("acme"), "docs", "docs/**")}
	if got := gate.ComputePathFacts(ctx, changed, sets); got.Available || len(got.Touches)+len(got.Only) != 0 {
		t.Errorf("facts = %+v, want facts that are not available", got)
	}
}

func checkNoPathFacts(t *testing.T, name string, changed gate.ChangedPaths) {
	t.Helper()

	all := pathSet(gate.NamespaceScope("acme"), "all", "**")

	if got := gate.ComputePathFacts(t.Context(), changed, []gate.PathSet{all}); got.Available ||
		len(got.Touches)+len(got.Only) != 0 {
		t.Errorf("%s: facts = %+v, want facts that are not available", name, got)
	}
}

// TestPathSetHostileInput proves that a path that is not clean is refused and
// never repaired, and that a stored set with a hostile glob gives no facts.
func TestPathSetHostileInput(t *testing.T) {
	t.Parallel()

	for _, p := range []string{
		"", "/etc/passwd", "../secrets", "docs/../secrets/key", "docs/..", "./docs/a.md", "docs//a.md", "docs/",
		`docs\a.md`, `..\secrets`, "docs/a\nb", "docs/a\x00", "docs/a\xff", "docs/a\uFFFD", "docs/a\u0085", "docs/a\u202Eb",
	} {
		changed, err := gate.NewChangedPaths(gate.PathList{Paths: []string{"docs/a.md", p}, Truncated: false})
		if !errors.Is(err, gate.ErrInvalid) {
			t.Errorf("NewChangedPaths(%q) = %v, want ErrInvalid", p, err)

			continue
		}

		if strings.ContainsAny(err.Error(), "\n\x00\u0085") || !utf8.ValidString(err.Error()) {
			t.Errorf("the error for %q holds the raw character", p)
		}

		checkNoPathFacts(t, p, changed)
	}

	acme := gate.NamespaceScope("acme")

	got := pathFactsOf(t, []string{"docs/a.md"}, pathSet(acme, "docs", "docs/**"), pathSet(acme, "bad", "../**"))
	if got.Available || len(got.Touches)+len(got.Only) != 0 {
		t.Errorf("facts with a stored set that is not valid = %+v, want facts that are not available", got)
	}

	// SQL and shell text is plain text for the matcher.
	text := "docs/'; DROP TABLE x;--$(id)"
	if got := pathFactsOf(t, []string{text}, pathSet(acme, "text", text)); !got.Only["text"] {
		t.Errorf("a path does not match the same text as a glob: %+v", got)
	}
}

// TestPathSetMatchIsBounded proves that a glob with many stars against long
// paths needs polynomial time. A recursive matcher does not end here.
func TestPathSetMatchIsBounded(t *testing.T) {
	t.Parallel()

	acme := gate.NamespaceScope("acme")
	start := time.Now()

	got := pathFactsOf(t,
		[]string{strings.Repeat("a", 4000), strings.Repeat("a/", 2000) + "a"},
		pathSet(acme, "stars", strings.Repeat("*a", 1000)+"b", strings.Repeat("**/a/", 500)+"b"))
	if !got.Available || got.Touches["stars"] {
		t.Errorf("facts = %+v, want available facts and no match", got)
	}

	if d := time.Since(start); d > time.Minute {
		t.Errorf("the match took %s, want less than one minute", d)
	}
}

// sampleRow is one row of the table of glob samples of the reference page.
var sampleRow = regexp.MustCompile("(?m)^\\| `([^`]+)` \\| `([^`]+)` \\| (yes|no) \\|$")

// TestPathSetGlobSamples runs each row of the table of glob samples of the
// reference page against the matcher, so that the page and the code agree.
func TestPathSetGlobSamples(t *testing.T) {
	t.Parallel()

	page, err := os.ReadFile("../../docs/reference/gate-config-api.md")
	if err != nil {
		t.Fatalf("read the reference page: %v", err)
	}

	rows := sampleRow.FindAllStringSubmatch(string(page), -1)
	if len(rows) < 15 {
		t.Fatalf("the reference page has %d glob samples, want at least 15", len(rows))
	}

	seen := map[string]bool{}

	for _, r := range rows {
		set := pathSet(gate.NamespaceScope("acme"), "sample", r[1])
		if err := set.Validate(); err != nil {
			t.Errorf("glob %q: %v", r[1], err)

			continue
		}

		if got := pathFactsOf(t, []string{r[2]}, set).Touches["sample"]; got != (r[3] == "yes") {
			t.Errorf("glob %q matches %q = %v, want %s", r[1], r[2], got, r[3])
		}

		seen[r[3]] = true
	}

	if len(slices.Collect(maps.Keys(seen))) != 2 {
		t.Error("the samples need a row with yes and a row with no")
	}
}
