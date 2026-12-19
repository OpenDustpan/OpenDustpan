package profile

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Kinds of a reference: how a document reads another profile.
const (
	// readImport is an item of imports.
	readImport = "imports"
	// readProfiles is a profiles["<name>"] read in an expression.
	readProfiles = "profiles"
)

// tagLatest is the tag that names the newest revision of a profile.
const tagLatest = "latest"

// maxTagLength is the longest name of a revision tag.
const maxTagLength = 63

// reference is one read of another profile that a document holds: an item
// of imports, or a profiles["<name>"] read in an expression. The name is a
// literal of the document.
type reference struct {
	// Name is the profile that the document reads.
	Name Name
	// At is the revision that the document names: empty or tagLatest for
	// the newest revision, a tag, or a revision number.
	At string
	// Kind is readImport or readProfiles.
	Kind string
}

// Number returns the revision number that r names, or 0 when r names a tag
// or the newest revision.
func (r reference) Number() int {
	n, err := strconv.Atoi(r.At)
	if err != nil {
		return 0
	}

	return n
}

// String returns the reference as the document writes it.
func (r reference) String() string {
	if r.At == "" {
		return string(r.Name)
	}

	return string(r.Name) + "@" + r.At
}

var (
	// profileReadRe finds a name that reads another profile in an expression.
	// The character before it must not continue a path or a string, so
	// values.profiles and values["profiles"] do not match.
	profileReadRe = regexp.MustCompile(`(^|[^\p{L}\p{Nd}_$."'])(profiles|imports)\b`)
	// literalIndex is the index after such a name: one string literal in
	// brackets.
	literalIndex = regexp.MustCompile(`^\s*\[\s*(?:"([^"\\]*)"|'([^'\\]*)')\s*\]`)
)

// references collects the reads of d and refuses each read that does not
// name a profile with a literal.
func (d *Document) references() ([]reference, error) {
	c := refCollector{out: nil}

	if err := c.addImports(mapGet(d.root, topImports)); err != nil {
		return nil, err
	}

	// The items of imports are names, not expressions: addImports read
	// them.
	for i := 0; i+1 < len(d.root.Content); i += pairSize {
		if d.root.Content[i].Value == topImports {
			continue
		}

		if err := c.addReads(d.root.Content[i+1]); err != nil {
			return nil, err
		}
	}

	// Each rule of checks is an expression with no "${ }".
	if checks := mapGet(d.root, topChecks); checks != nil {
		for _, item := range checks.Content {
			if err := c.addRuleReads(mapGet(item, "rule")); err != nil {
				return nil, err
			}
		}
	}

	return c.out, nil
}

// refCollector holds the reads that references found, each once.
type refCollector struct {
	out []reference
}

func (c *refCollector) add(r reference) {
	if !slices.Contains(c.out, r) {
		c.out = append(c.out, r)
	}
}

// addImports adds each item of the imports node n.
func (c *refCollector) addImports(n *yaml.Node) error {
	if n == nil {
		return nil
	}

	for _, item := range n.Content {
		r, err := importReference(item)
		if err != nil {
			return err
		}

		c.add(r)
	}

	return nil
}

// addReads adds the profiles[...] reads of each scalar of n that holds "${".
func (c *refCollector) addReads(n *yaml.Node) error {
	return walkScalars(n, func(scalar *yaml.Node) error {
		if !strings.Contains(scalar.Value, "${") {
			return nil
		}

		return c.addScalarReads(scalar)
	})
}

// addRuleReads adds the profiles[...] reads of each scalar of n. Each scalar
// of a rule is an expression with no "${ }".
func (c *refCollector) addRuleReads(n *yaml.Node) error {
	return walkScalars(n, c.addScalarReads)
}

// addScalarReads adds the profiles[...] reads of the scalar n.
func (c *refCollector) addScalarReads(n *yaml.Node) error {
	refs, err := profileReads(n)
	if err != nil {
		return err
	}

	for _, r := range refs {
		c.add(r)
	}

	return nil
}

// walkScalars runs fn on each scalar of n, in document order, and stops at the
// first error.
func walkScalars(n *yaml.Node, fn func(*yaml.Node) error) error {
	if n == nil {
		return nil
	}

	if n.Kind == yaml.ScalarNode {
		return fn(n)
	}

	for _, child := range n.Content {
		if err := walkScalars(child, fn); err != nil {
			return err
		}
	}

	return nil
}

// importReference reads one item of imports: a name with an optional
// "@<tag or number>", or a map with "profile" and an optional "at".
func importReference(item *yaml.Node) (reference, error) {
	text := importName(item)

	if item.Kind == yaml.MappingNode {
		if at := mapGet(item, "at"); at != nil {
			if at.Kind != yaml.ScalarNode || strings.Contains(text, "@") {
				return reference{}, fmt.Errorf("%w: line %d: an import names its revision once: with @ or with at",
					ErrInvalid, item.Line)
			}

			text += "@" + at.Value
		}
	}

	r, err := parseReference(text, readImport)
	if err != nil {
		return reference{}, fmt.Errorf("%w: imports: %q is not a profile name with an optional @tag or @number",
			ErrInvalid, text)
	}

	return r, nil
}

// parseReference reads "<name>", "<name>@<tag>" or "<name>@<number>".
func parseReference(text, kind string) (reference, error) {
	base, at, hasAt := strings.Cut(text, "@")

	name, err := ParseName(base)
	if err != nil {
		return reference{}, err
	}

	if hasAt && !validAt(at) {
		return reference{}, fmt.Errorf("%w: %q names no tag and no revision number", ErrInvalid, text)
	}

	return reference{Name: name, At: at, Kind: kind}, nil
}

// validAt reports whether at is a revision number of 1 or more, or a tag
// name: 1 to 63 characters of a-z, 0-9, ".", "_" and "-" that starts with a
// letter.
func validAt(at string) bool {
	if n, err := strconv.Atoi(at); err == nil {
		return n >= 1 && strconv.Itoa(n) == at
	}

	if at == "" || len(at) > maxTagLength || at[0] < 'a' || at[0] > 'z' {
		return false
	}

	return validSegment(at)
}

// profileReads returns the profiles["<name>"] reads of the expressions in n.
// A read with no literal name, for example profiles[values.name] or
// profiles.name, fails with ErrInvalid: the save must find each profile that
// a document reads from its text. An imports[...] read must also name a
// literal, and names an import that the document declares, so it adds no
// reference.
func profileReads(n *yaml.Node) ([]reference, error) {
	text := n.Value

	var out []reference

	for _, m := range profileReadRe.FindAllStringSubmatchIndex(text, -1) {
		word := text[m[4]:m[5]]

		idx := literalIndex.FindStringSubmatch(text[m[5]:])
		if idx == nil {
			return nil, fmt.Errorf("%w: line %d: %s[...] must name a profile with a string literal, "+
				"for example %s[\"shared/tags\"]", ErrInvalid, n.Line, word, word)
		}

		literal := idx[1] + idx[2]

		r, err := parseReference(literal, readProfiles)
		if err != nil {
			return nil, fmt.Errorf("%w: line %d: %s[%q] does not name a profile with an optional @tag or @number",
				ErrInvalid, n.Line, word, literal)
		}

		if word == readProfiles {
			out = append(out, r)
		}
	}

	return out, nil
}
