package gate

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Audit actions of the writes of path sets. They name the entry only. The
// authorization action of the route is a different value.
const (
	AuditSetPathSet                = "namespace:set-path-set"
	AuditDeletePathSet             = "namespace:delete-path-set"
	AuditInstallationSetPathSet    = "installation:set-path-set"
	AuditInstallationDeletePathSet = "installation:delete-path-set"
)

// MaxPathSetBytes bounds the sum of the bytes of the globs of a path set.
const MaxPathSetBytes = 8 << 10

// globRefused holds the characters that a glob does not take. Each one has a
// special meaning in some glob dialect, so a glob that holds one would not mean
// here what its author expects. A question mark matches such a character in a
// path, but no path with a backslash is a clean path.
const globRefused = `\[]{}!`

// Validate returns an error that wraps ErrInvalid for a path set with an ID
// that ParseID refuses, with no glob, with more than MaxPathSetGlobs globs,
// with a repeated glob, or with a glob outside the glob grammar. It returns an
// error that wraps ErrLimit above MaxPathSetBytes. Each write path calls it, in
// the service and in the store.
//
// A glob is a relative path with "/" between its segments. In a segment, "*"
// matches any run of characters and "?" matches one character. Neither matches
// "/". A segment that is "**" matches zero or more whole segments.
func (p PathSet) Validate() error {
	if _, err := ParseID(string(p.ID)); err != nil {
		return err
	}

	if len(p.Globs) == 0 || len(p.Globs) > MaxPathSetGlobs {
		return fmt.Errorf("%w: a path set holds 1 to %d globs, and this one holds %d",
			ErrInvalid, MaxPathSetGlobs, len(p.Globs))
	}

	return validateGlobs("globs", p.Globs)
}

// validateGlobs returns an error that wraps ErrInvalid for a repeated glob and
// for a glob outside the glob grammar, and one that wraps ErrLimit above
// MaxPathSetBytes. field is the name of the list in the message.
func validateGlobs(field string, globs []string) error {
	size := 0
	for _, g := range globs {
		size += len(g)
	}

	if size > MaxPathSetBytes {
		return fmt.Errorf("%w: the globs hold %d bytes, above %d", ErrLimit, size, MaxPathSetBytes)
	}

	seen := make(map[string]struct{}, len(globs))

	for i, g := range globs {
		if reason := globProblem(g); reason != "" {
			return fmt.Errorf("%w: %s[%d] %.200q %s", ErrInvalid, field, i, g, reason)
		}

		if _, ok := seen[g]; ok {
			return fmt.Errorf("%w: %s[%d] %.200q is in the list two times", ErrInvalid, field, i, g)
		}

		seen[g] = struct{}{}
	}

	return nil
}

// globProblem says why g is outside the glob grammar, or returns an empty
// string for a valid glob.
func globProblem(g string) string {
	switch {
	case g == "":
		return "is empty"
	case !utf8.ValidString(g):
		return "is not valid UTF-8"
	case hasControl(g):
		return "holds a hidden character, for example a control character, or the character U+FFFD"
	case strings.ContainsAny(g, globRefused):
		return `holds one of the characters \ [ ] { } !. Use ? to match one of [ ] { } !`
	}

	for segment := range strings.SplitSeq(g, "/") {
		switch {
		case segment == "":
			return "has an empty segment. Write a relative path with one / between two segments"
		case segment == "." || segment == "..":
			return "has a segment . or .. that no changed path has"
		case strings.Contains(segment, "**") && segment != "**":
			return "has ** next to other characters. Write ** as a whole segment"
		}
	}

	return ""
}

// PathSets returns the path sets stored at scope, ordered by ID. It returns
// none of a wider scope. It returns namespace.ErrNotFound when no namespace has
// the name of scope.
func (s *ConfigService) PathSets(ctx context.Context, scope Scope) ([]PathSet, error) {
	if err := s.requireRead(ctx, scope); err != nil {
		return nil, err
	}

	sets, err := s.store.PathSets().List(ctx, scope)
	if err != nil {
		return nil, fmt.Errorf("list the path sets: %w", err)
	}

	return sets, nil
}

// PathSet returns the path set id of scope, or ErrNotFound. It returns
// namespace.ErrNotFound when no namespace has the name of scope.
func (s *ConfigService) PathSet(ctx context.Context, scope Scope, id ID) (PathSet, error) {
	if err := s.requireRead(ctx, scope); err != nil {
		return PathSet{}, err
	}

	p, err := s.store.PathSets().Get(ctx, scope, id)
	if err != nil {
		return PathSet{}, fmt.Errorf("read the path set: %w", err)
	}

	return p, nil
}

// requireRead refuses a scope that holds no path set, and a namespace that
// does not exist.
func (s *ConfigService) requireRead(ctx context.Context, scope Scope) error {
	if err := requireScope(scope, useRead); err != nil {
		return err
	}

	return s.requireNamespace(ctx, scope)
}

// PutPathSet stores p at p.Scope and returns it with its new version. The
// version rules and the entry follow PutGate. reason is the reason of a change
// of a path set that a final gate reads. It returns ErrInvalid for a path set
// that Validate refuses and for an ID that a wider or a narrower scope of the
// same chain holds, ErrLimit above MaxPathSetBytes or MaxPathSetsPerScope,
// ErrFinal for a change that needs a reason, and ErrConflict for a stale
// version.
func (s *ConfigService) PutPathSet(
	ctx context.Context, p PathSet, prev int64, reason string, e audit.Entry,
) (PathSet, error) {
	// Defense in depth: prepare refuses the scope too, and the store has no row
	// for it. This check stays, so that a refused scope is the first answer.
	if err := requireScope(p.Scope, useWrite); err != nil {
		return PathSet{}, err
	}

	if err := p.Validate(); err != nil {
		return PathSet{}, err
	}

	if err := validateReason(reason); err != nil {
		return PathSet{}, err
	}

	object := p.Scope.Key() + "/path-sets/" + string(p.ID)

	fence, entry, err := s.prepare(ctx, p.Scope, e, object, writeSetPathSet)
	if err != nil {
		return PathSet{}, err
	}

	entry.Changes = withReason(putChanges("path-set/"+string(p.ID), prev), reason)

	version, err := s.store.PathSets().Put(ctx, p, prev, fence, entry)
	if err != nil {
		return PathSet{}, fmt.Errorf("store the path set: %w", err)
	}

	p.Version = version

	return p, nil
}

// DeletePathSet removes ref.ID of ref.Scope when its version is ref.Version.
// reason is the reason of the delete of a path set that a final gate reads. It
// returns ErrNotFound for an unknown path set, ErrConflict for another version,
// and ErrInvalid, with the name of each reader, for a path set that a stored
// gate, approval default or ownership rule reads.
func (s *ConfigService) DeletePathSet(ctx context.Context, ref ObjectRef, reason string, e audit.Entry) error {
	if err := validateReason(reason); err != nil {
		return err
	}

	return s.deleteObject(ctx, ref, e, deleteSpec{
		segment: "path-sets", action: writeDeletePathSet, noun: "path set",
		changes: withReason(deleteChanges("path-set/"+string(ref.ID), ref.Version), reason),
		remove: func(fence namespace.Fence, entry audit.Entry) error {
			return s.store.PathSets().Delete(ctx, ref, fence, entry)
		},
	})
}
