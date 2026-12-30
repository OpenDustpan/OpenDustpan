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
	// maxChangedPathBytes bounds one path. The time of one match grows with the
	// length of the path, so this limit also bounds the work between two reads
	// of the context.
	maxChangedPathBytes = 4096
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
	// Complete is true when the source says that Paths holds each changed path.
	// The zero value is thus a list that the server does not trust: a source
	// that sets nothing does not say that nothing changed.
	Complete bool
}

// newChangedPaths returns the changed paths of list. With an error, the result
// is the zero value. The error wraps ErrUnavailable for a list that is not
// complete, because a part of the paths says nothing about the rest. It wraps
// ErrLimit above a limit, and ErrInvalid for a path that is not clean.
// newChangedPaths never repairs a path: a repaired path could match another set
// than the file does.
func newChangedPaths(list pathList) (changedPaths, error) {
	if !list.Complete {
		return changedPaths{paths: nil, known: false},
			fmt.Errorf("%w: the list of the changed paths is not complete", ErrUnavailable)
	}

	paths := list.Paths
	if len(paths) > maxChangedPaths {
		return changedPaths{paths: nil, known: false},
			fmt.Errorf("%w: the change has %d paths, above %d", ErrLimit, len(paths), maxChangedPaths)
	}

	size := 0
	split := make([][]string, 0, len(paths))

	for i, p := range paths {
		if len(p) > maxChangedPathBytes {
			return changedPaths{paths: nil, known: false},
				fmt.Errorf("%w: the changed path %d holds more than %d bytes", ErrLimit, i, maxChangedPathBytes)
		}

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
	// Defense in depth: hasControl refuses the replacement character that Go
	// reads for a byte that is not valid; the check of the text stays so that a
	// change of hasControl cannot let such a path pass.
	if !utf8.ValidString(p) || hasControl(p) || strings.Contains(p, `\`) {
		return false
	}

	return !slices.ContainsFunc(segments, func(s string) bool { return s == "" || s == "." || s == ".." })
}

// computePathFacts returns the path facts of a change for sets, the path sets
// that hold for the unit. Touches is true for a set that at least one path
// matches. Only is true for a set that each path matches, when at least one path
// changed. The facts are not available when changed is not known. They are not
// available, with an error, when a set is not valid (ErrInvalid) and when ctx
// ends first: the caller bounds the time with ctx.
func computePathFacts(ctx context.Context, changed changedPaths, sets []PathSet) (PathFacts, error) {
	unknown := PathFacts{Available: false, Changed: nil, Touches: nil, Only: nil}
	if !changed.known {
		return unknown, nil
	}

	facts := PathFacts{
		Available: true,
		Changed:   make([]string, len(changed.paths)),
		Touches:   make(map[ID]bool, len(sets)),
		Only:      make(map[ID]bool, len(sets)),
	}

	for i, segments := range changed.paths {
		facts.Changed[i] = strings.Join(segments, "/")
	}

	for i := range sets {
		// Defense in depth: the service and the store check a path set at its
		// save too; this check stays because a row can come from a restored
		// backup or from another version of the server.
		if err := sets[i].Validate(); err != nil {
			return unknown, fmt.Errorf("the stored path set %.64q: %w", sets[i].ID, err)
		}

		matched, err := matchedPaths(ctx, changed.paths, sets[i].Globs)
		if err != nil {
			return unknown, fmt.Errorf("match the changed paths with the path set %q: %w", sets[i].ID, err)
		}

		facts.Touches[sets[i].ID] = matched > 0
		facts.Only[sets[i].ID] = matched > 0 && matched == len(changed.paths)
	}

	return facts, nil
}

// matchedPaths returns the number of the paths that at least one of globs
// matches. It reads ctx before and after each glob, so it gives no number when
// ctx ended.
func matchedPaths(ctx context.Context, paths [][]string, globs []string) (int, error) {
	split := make([][]string, 0, len(globs))
	for _, g := range globs {
		split = append(split, strings.Split(g, "/"))
	}

	matched := 0

	for _, p := range paths {
		for _, g := range split {
			if err := ctx.Err(); err != nil {
				return 0, fmt.Errorf("the time ended: %w", err)
			}

			if matchSegments(g, p) {
				matched++

				break
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return 0, fmt.Errorf("the time ended: %w", err)
	}

	return matched, nil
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
