package profile

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"opendustpan.org/opendustpan/internal/exprtext"
)

var (
	// foreignName is a name of an expression that reads outside values. A name
	// after a dot or in an index is a key.
	foreignName = regexp.MustCompile(
		`(?:^|[^.\p{L}\p{Nd}_$'"])((?:providers|rotators|imports|profiles|context)\b(?:` + pathSegment1 + `)?)`,
	)
	envName = regexp.MustCompile(`\$env\b`)
)

// blockInputs follows what a login block with a flag reads, through each
// expression. A flag belongs to one document, so each input must too: a change of
// another profile must not change what the flag allows.
type blockInputs struct {
	doc  *Document
	name string
	seen map[string]bool
	// order is the expressions of the document in the order of the open.
	order []string
	// current is the expression that follow reads, or "" for the block.
	current string
}

// checkFlaggedBlocks checks the flag of each login block.
func (d *Document) checkFlaggedBlocks() error {
	for _, b := range d.blocks {
		if mapGet(b.node, blockApplies) != nil {
			return fmt.Errorf("%w: %s.%s: only a static secret with %s: %s can hold %s", ErrInvalid, topProviders,
				b.entry.Path, keyEntryAccess, AccessWrite, keyApplies)
		}

		if !b.entry.AllowUntrustedPreviews {
			continue
		}

		if login := mapGet(b.node, "login"); login != nil {
			return fmt.Errorf("%w: %s.%s: a block with %s cannot use the block %s: remove the flag or the field login",
				ErrInvalid, topProviders, b.entry.Path, blockPreviews, login.Value)
		}

		in := blockInputs{
			doc: d, name: b.entry.Path, seen: map[string]bool{},
			order: d.expressionOrder(map[string][]string{"": {}}), current: "",
		}
		if err := in.follow(b.node); err != nil {
			return err
		}
	}

	return nil
}

// refuse returns the error for an input that a block with a flag cannot read.
func (in *blockInputs) refuse(what string) error {
	return fmt.Errorf("%w: %s.%s: a block with %s cannot read %s", ErrInvalid, topProviders, in.name, blockPreviews,
		what)
}

// follow checks each expression in n.
func (in *blockInputs) follow(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		return in.followText(n.Value)
	}

	for _, c := range n.Content {
		if err := in.follow(c); err != nil {
			return err
		}
	}

	return nil
}

func (in *blockInputs) followText(text string) error {
	if !strings.Contains(text, "${") {
		return nil
	}

	spans, err := splitTemplate(text)
	if err != nil {
		return in.refuse("an expression with no end")
	}

	for _, span := range spans {
		if !span.expr {
			continue
		}

		if err := in.followExpression(span.text); err != nil {
			return err
		}
	}

	return nil
}

// followExpression checks the names that one expression reads. The scan reads the
// text with its quoted strings blanked, as the open does.
func (in *blockInputs) followExpression(source string) error {
	bare, err := exprtext.BlankQuoted(source)
	if err != nil {
		return fmt.Errorf("%w: %s.%s: %w", ErrInvalid, topProviders, in.name, err)
	}

	if m := foreignName.FindStringSubmatch(bare); m != nil {
		return in.refuse(m[1] + ", which is not a value of this document")
	}

	if envName.MatchString(bare) {
		return in.refuse("$env")
	}

	for _, p := range refsInText("${" + bare + "}") {
		if err := in.followPath(p); err != nil {
			return err
		}
	}

	return nil
}

// followPath checks the value at p and what it reads.
func (in *blockInputs) followPath(p []string) error {
	key := joinSegments(p)

	// The open computes the expressions in order, so the reader of a later one gets
	// the value of an import. This check runs for each reader of the path.
	if at := slices.Index(in.order, in.current); at >= 0 {
		for _, later := range in.doc.expressionOrder(map[string][]string{key: p}) {
			if slices.Index(in.order, later) >= at {
				return in.refuse(later + " in " + in.current + ", because it comes later: move it up")
			}
		}
	}

	if in.seen[key] {
		return nil
	}

	in.seen[key] = true

	n := in.doc.nodeAt(p)
	if n == nil {
		return in.refuse(topValues + key + ", which this document does not hold")
	}

	if n.Kind == yaml.MappingNode && !isEntryMap(n) && len(importsOf(in.doc)) > 0 {
		return in.refuse(topValues + key + ", because an import can add values to a map: read one value")
	}

	return in.followValue(topValues+key, n)
}

// followValue checks the leaves under n.
func (in *blockInputs) followValue(at string, n *yaml.Node) error {
	if n.Kind == yaml.MappingNode && !isEntryMap(n) {
		for i := 0; i+1 < len(n.Content); i += pairSize {
			if err := in.followValue(at+joinSegments([]string{n.Content[i].Value}), n.Content[i+1]); err != nil {
				return err
			}
		}

		return nil
	}

	if access := mapGet(n, keyEntryAccess); isEntryMap(n) && access != nil && access.Value == string(AccessWrite) {
		return in.refuse(at + ", because its access is write")
	}

	reader := in.current
	in.current = at

	defer func() { in.current = reader }()

	return in.follow(n)
}
