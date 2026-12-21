package trigger

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

// Bounds of the paths of a trigger.
const (
	// MaxPaths is the most patterns in the paths of a trigger.
	MaxPaths = 64
	// MaxPathPatternBytes is the longest pattern in the paths of a trigger.
	MaxPathPatternBytes = 255
	// allPaths is the pattern of the root of the repository.
	allPaths = "."
	// anySegments is the pattern segment that matches zero or more segments.
	anySegments = "**"
	// pathSeparator joins the patterns in the stored text. No pattern holds it:
	// a pattern has no control character.
	pathSeparator = "\n"
)

// Paths is the paths filter of a review-request-push trigger: the patterns of
// the files in the repository that the trigger watches. The zero value is a
// filter that nobody set. The trigger then watches the working directory of the
// code location of its unit (EffectivePaths).
//
// A pattern is a clean relative path from the root of the repository. It
// matches the file of that name, and each file below the directory of that name.
// In one segment, "*" matches any characters and "?" matches one character. A
// segment "**" matches zero or more segments. The pattern "." matches each file.
//
// Paths is comparable, so that two triggers compare with ==. The field is not
// exported: NewPaths and StoredPaths make a value, and Validate checks it.
type Paths struct {
	text string
}

// NewPaths returns the filter with patterns, in their order. An empty list
// gives the zero value. It returns an error that wraps ErrInvalid, and names the
// pattern, for a pattern that is not valid or that the list holds twice, and for
// more than MaxPaths patterns. It never changes a pattern to make it valid.
func NewPaths(patterns []string) (Paths, error) {
	if err := validatePatterns(patterns); err != nil {
		return Paths{text: ""}, err
	}

	return Paths{text: strings.Join(patterns, pathSeparator)}, nil
}

// StoredPaths returns the filter that a store holds as text, with no check. A
// stored row is untrusted: Trigger.Validate refuses a filter that NewPaths would
// refuse.
func StoredPaths(text string) Paths {
	return Paths{text: text}
}

// Text returns the form of p that a store holds. It is empty when nobody set
// the filter.
func (p Paths) Text() string {
	return p.text
}

// IsZero reports whether nobody set the filter.
func (p Paths) IsZero() bool {
	return p.text == ""
}

// Patterns returns the patterns of p in their order, and nil when nobody set
// the filter. Each call returns a new slice.
func (p Paths) Patterns() []string {
	if p.IsZero() {
		return nil
	}

	return strings.Split(p.text, pathSeparator)
}

// Validate returns an error that wraps ErrInvalid when NewPaths would refuse
// the patterns of p.
//
// Defense in depth: NewPaths checks the same rules. This check stays so that a
// row that another version or a restore wrote cannot give a filter that the
// rules refuse. It does not rely on NewPaths.
func (p Paths) Validate() error {
	return validatePatterns(p.Patterns())
}

// Match reports whether file matches a pattern of p. A file that is not a clean
// relative path in the repository matches nothing, and a filter that nobody set
// matches nothing.
func (p Paths) Match(file string) bool {
	if !cleanRelative(file) || file == allPaths {
		return false
	}

	segments := strings.Split(file, "/")

	return slices.ContainsFunc(p.Patterns(), func(pattern string) bool {
		return pattern == allPaths || matchSegments(strings.Split(pattern, "/"), segments)
	})
}

// EffectivePaths returns the paths that t watches, and the level that gave
// them. s is the settings record of the unit of t, or nil for a unit with no
// record. A trigger with its own filter gives its patterns and OriginTrigger. A
// trigger with none gives the working directory of the code location of the
// unit, with the origin that the unit settings give for it. That directory is a
// literal name and not a pattern: it can hold "*" or "[", so a caller must not
// give it to NewPaths or to Match.
func EffectivePaths(t *Trigger, s *unitsettings.Settings) ([]string, unitsettings.Origin) {
	if !t.Paths.IsZero() {
		return t.Paths.Patterns(), OriginTrigger
	}

	// The directory comes from the unit alone, so the levels above it are empty.
	var (
		defaults unitsettings.NamespaceDefaults
		outside  unitsettings.Context
	)

	dir := unitsettings.Resolve(s, defaults, outside).Directory

	return []string{dir.Value}, dir.Origin
}

// OriginTrigger is the origin of paths that the trigger itself sets.
const OriginTrigger unitsettings.Origin = "trigger"

// validatePatterns checks each pattern and the length of the list.
func validatePatterns(patterns []string) error {
	if len(patterns) > MaxPaths {
		return fmt.Errorf("%w: the paths have at most %d patterns, got %d", ErrInvalid, MaxPaths, len(patterns))
	}

	seen := make(map[string]struct{}, len(patterns))

	for _, pattern := range patterns {
		if err := validatePattern(pattern); err != nil {
			return err
		}

		if _, dup := seen[pattern]; dup {
			return fmt.Errorf("%w: the paths have the pattern %s twice", ErrInvalid, quote(pattern))
		}

		seen[pattern] = struct{}{}
	}

	return nil
}

// validatePattern checks one pattern.
func validatePattern(pattern string) error {
	switch {
	case len(pattern) > MaxPathPatternBytes:
		return fmt.Errorf("%w: the paths pattern %s has more than %d bytes", ErrInvalid, quote(pattern),
			MaxPathPatternBytes)
	case !cleanRelative(pattern):
		return fmt.Errorf("%w: the paths pattern %s is not a clean relative path in the repository", ErrInvalid,
			quote(pattern))
	case strings.ContainsAny(pattern, "[]{}!"):
		// Another glob dialect gives these characters a meaning. A refusal is
		// clearer than a pattern that matches nothing.
		return fmt.Errorf("%w: the paths pattern %s has one of the characters []{}!, which have no meaning here",
			ErrInvalid, quote(pattern))
	}

	for segment := range strings.SplitSeq(pattern, "/") {
		if segment != anySegments && strings.Contains(segment, anySegments) {
			return fmt.Errorf("%w: in the paths pattern %s, \"**\" must be a whole segment", ErrInvalid,
				quote(pattern))
		}
	}

	return nil
}

// cleanRelative reports whether p is a clean path inside the repository, or
// "." for its root.
func cleanRelative(p string) bool {
	return p != "" && utf8.ValidString(p) && !ident.HasHidden(p) && !strings.ContainsRune(p, '\\') &&
		!strings.HasPrefix(p, "/") && path.Clean(p) == p && p != ".." && !strings.HasPrefix(p, "../")
}

// matchSegments reports whether pattern matches file or a directory above it.
// It visits each pair of a pattern segment and a file segment once, so its work
// is bounded for each pattern.
func matchSegments(pattern, file []string) bool {
	// reached[i] is true when the pattern segments so far match file[:i].
	reached := make([]bool, len(file)+1)
	reached[0] = true

	for _, segment := range pattern {
		next := make([]bool, len(file)+1)

		if segment == anySegments {
			open := false
			for i := range reached {
				open = open || reached[i]
				next[i] = open
			}
		} else {
			for i, name := range file {
				next[i+1] = reached[i] && matchSegment([]rune(segment), []rune(name))
			}
		}

		reached = next
	}

	// A match of a prefix of file is a match of a directory above it.
	return slices.Contains(reached, true)
}

// matchSegment reports whether pattern matches the whole of name. After a
// mismatch it goes back only to the last "*", so its work is at most the product
// of the two lengths.
func matchSegment(pattern, name []rune) bool {
	p, n := 0, 0
	star, resume := -1, 0

	for n < len(name) {
		switch {
		case p < len(pattern) && pattern[p] == '*':
			star, resume = p, n
			p++
		case p < len(pattern) && (pattern[p] == '?' || pattern[p] == name[n]):
			p++
			n++
		case star >= 0:
			resume++
			p, n = star+1, resume
		default:
			return false
		}
	}

	for p < len(pattern) && pattern[p] == '*' {
		p++
	}

	return p == len(pattern)
}

// Watches reports whether a change of file matters to t. file is a name that Git
// gives, from the root of the repository. directory is the working directory of
// the unit, which t watches when it has no paths of its own. It is a literal name
// and not a pattern.
//
// Git allows names that no pattern can name, for example with a line break. Such
// a file, and one that Git does not allow, for example with dot-dot, counts as a
// change that matters. The answer only decides about a plan: no code opens file.
func (t Trigger) Watches(file, directory string) bool {
	if !cleanRelative(file) {
		return true
	}

	if t.Paths.IsZero() {
		return directory == allPaths || file == directory || strings.HasPrefix(file, directory+"/")
	}

	return t.Paths.Match(file)
}
