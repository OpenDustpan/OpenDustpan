package gate

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// The limits of a list of changed paths. Above a limit, the server does not
// know the changed paths, so the path facts are not available.
const (
	// maxChangedPaths is the most paths of a list.
	maxChangedPaths = 4096
	// maxChangedPathsBytes bounds the sum of the bytes of the paths.
	maxChangedPathsBytes = 1 << 20
)

// changedPaths is the full list of the paths that a change adds, changes or
// deletes. newChangedPaths makes it. The zero value is a list that the server
// does not know.
type changedPaths struct {
	paths [][]string
	known bool
}

// pathList is the list of changed paths that a source gives.
type pathList struct {
	// Paths are relative to the root of the repository, with "/" between their
	// segments.
	Paths []string
	// Truncated is true when the source left out a path.
	Truncated bool
}

// newChangedPaths returns the changed paths of list. For a truncated list, the
// result is the zero value, because a part of the paths says nothing about the
// rest. It returns the zero value and
// an error that wraps ErrLimit above maxChangedPaths or maxChangedPathsBytes,
// and one that wraps ErrInvalid for a path that is not clean. It never repairs a
// path: a repaired path could match another set than the file does.
func newChangedPaths(list pathList) (changedPaths, error) {
	if list.Truncated {
		return changedPaths{paths: nil, known: false}, nil
	}

	paths := list.Paths
	if len(paths) > maxChangedPaths {
		return changedPaths{paths: nil, known: false},
			fmt.Errorf("%w: the change has %d paths, above %d", ErrLimit, len(paths), maxChangedPaths)
	}

	size := 0
	split := make([][]string, 0, len(paths))

	for i, p := range paths {
		if size += len(p); size > maxChangedPathsBytes {
			return changedPaths{paths: nil, known: false},
				fmt.Errorf("%w: the changed paths hold more than %d bytes", ErrLimit, maxChangedPathsBytes)
		}

		segments := strings.Split(p, "/")
		if !cleanPath(p, segments) {
			return changedPaths{paths: nil, known: false},
				fmt.Errorf("%w: the changed path %d is not a clean relative path: %.200q", ErrInvalid, i, p)
		}

		split = append(split, segments)
	}

	return changedPaths{paths: split, known: true}, nil
}

// cleanPath reports whether p, with its segments, is a clean relative path. It
// refuses a hidden character, and the replacement character, which comes from a
// lossy decode: the text may then not be the path of the file.
func cleanPath(p string, segments []string) bool {
	if !utf8.ValidString(p) || hasControl(p) || strings.Contains(p, `\`) {
		return false
	}

	return !slices.ContainsFunc(segments, func(s string) bool { return s == "" || s == "." || s == ".." })
}

// computePathFacts returns the path facts of a change for sets, the path sets
// that hold for the unit. Touches is true for a set that at least one path
// matches. Only is true for a set that each path matches, when at least one path
// changed. The facts are not available when changed is not known, when a set is
// not valid, or when ctx ends first: the caller bounds the time with ctx.
func computePathFacts(ctx context.Context, changed changedPaths, sets []PathSet) PathFacts {
	unknown := PathFacts{Available: false, Touches: nil, Only: nil}
	if !changed.known {
		return unknown
	}

	facts := PathFacts{
		Available: true, Touches: make(map[ID]bool, len(sets)), Only: make(map[ID]bool, len(sets)),
	}

	for i := range sets {
		// Defense in depth: the service and the store check a path set at its
		// save too; this check stays because a row can come from a restored
		// backup or from another version of the server.
		if sets[i].Validate() != nil {
			return unknown
		}

		globs := make([][]string, 0, len(sets[i].Globs))
		for _, g := range sets[i].Globs {
			globs = append(globs, strings.Split(g, "/"))
		}

		matched := 0

		for _, p := range changed.paths {
			if ctx.Err() != nil {
				return unknown
			}

			if slices.ContainsFunc(globs, func(g []string) bool { return matchSegments(g, p) }) {
				matched++
			}
		}

		facts.Touches[sets[i].ID] = matched > 0
		facts.Only[sets[i].ID] = matched > 0 && matched == len(changed.paths)
	}

	return facts
}

// matchSegments reports whether the segments of a glob match all the segments of
// a path. The segment "**" matches zero or more segments.
func matchSegments(glob, path []string) bool {
	return matchRuns(len(glob), len(path),
		func(i int) bool { return glob[i] == "**" },
		func(i, j int) bool { return matchSegment(glob[i], path[j]) })
}

// matchSegment reports whether one segment of a glob matches one segment of a
// path. "*" matches zero or more characters, and "?" matches one character.
func matchSegment(glob, segment string) bool {
	if !strings.ContainsAny(glob, "*?") {
		return glob == segment
	}

	g, s := []rune(glob), []rune(segment)

	return matchRuns(len(g), len(s),
		func(i int) bool { return g[i] == '*' },
		func(i, j int) bool { return g[i] == '?' || g[i] == s[j] })
}

// matchRuns matches a pattern of m elements against a text of n elements. star
// reports whether the pattern element i matches a run of any length, and one
// whether it matches the text element j. A mismatch goes back to the last star
// only, so the work is at most m times n calls of one. A recursive matcher can
// need exponential time for a pattern with many stars.
func matchRuns(m, n int, star func(i int) bool, one func(i, j int) bool) bool {
	i, j := 0, 0
	lastStar, resume := -1, 0

	for j < n {
		switch {
		case i < m && star(i):
			lastStar, resume = i, j
			i++
		case i < m && one(i, j):
			i++
			j++
		case lastStar >= 0:
			resume++
			i, j = lastStar+1, resume
		default:
			return false
		}
	}

	for i < m && star(i) {
		i++
	}

	return i == m
}
