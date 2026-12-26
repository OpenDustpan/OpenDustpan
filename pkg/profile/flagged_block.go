package profile

import (
	"fmt"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
)

// foreignName finds a name of an expression that reads outside values. A name after
// one dot, or at the start of a quoted text, is a key. The scan does not know where
// a quoted text or a comment ends, so it also takes a name in the middle of one: it
// refuses too much and never too little.
var foreignName = regexp.MustCompile(
	`(?:^|\.\.|[^.\p{L}\p{Nd}_$'"])((?:providers|rotators|imports|profiles|context)\b(?:` + pathSegment1 + `)?)`,
)

// notInOrder is the position of a node that is no expression of values.
const notInOrder = -1

// blockInputs follows what a login block with a flag reads, through each
// expression. A flag belongs to one document, so each input must too: a change of
// another profile must not change what the flag allows.
type blockInputs struct {
	doc   *Document
	name  string
	reads readsOf
	seen  map[*yaml.Node]bool
	// order is the position of each expression in the order of the open, and last
	// the latest position at or under a node.
	order, last map[*yaml.Node]int
	// reader is the path of the expression that follow reads, and position its
	// place in order.
	reader   string
	position int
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
	}

	return nil
}

// checkFlaggedInputs checks what each login block with a flag reads.
func (d *Document) checkFlaggedInputs(reads readsOf) error {
	order, last := map[*yaml.Node]int{}, map[*yaml.Node]int{}

	for i, l := range d.leaves {
		if text, ok := l.entry.Value.(string); ok && strings.Contains(text, "${") {
			order[l.node] = i
		}
	}

	for _, b := range d.blocks {
		if !b.entry.AllowUntrustedPreviews {
			continue
		}

		in := blockInputs{
			doc: d, name: b.entry.Path, reads: reads, seen: map[*yaml.Node]bool{}, order: order, last: last,
			reader: "", position: notInOrder,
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

// followExpression checks the names that one expression reads.
func (in *blockInputs) followExpression(source string) error {
	if m := foreignName.FindStringSubmatch(source); m != nil {
		return in.refuse(m[1] + ", which is not a value of this document")
	}

	if strings.Contains(source, "$env") {
		return in.refuse("$env")
	}

	paths, err := in.reads(source)
	if err != nil {
		return in.refuse("an expression that does not parse")
	}

	for _, p := range paths {
		if err := in.followPath(p); err != nil {
			return err
		}
	}

	return nil
}

// followPath checks the value at p and what it reads.
func (in *blockInputs) followPath(p []string) error {
	n, depth := in.doc.resolve(p)
	if n == nil {
		return in.refuse(topValues + joinSegments(p) + ", which this document does not hold")
	}

	// The path can go on below an expression, so the name is the one of the node.
	at := topValues + joinSegments(p[:depth])

	// The open computes the expressions in order, so the reader of a later one gets
	// the value of an import. This check runs for each reader of the node.
	if in.position != notInOrder && in.latest(n) >= in.position {
		return in.refuse(at + " in " + in.reader + ", because it comes later: move it up")
	}

	if in.seen[n] {
		return nil
	}

	if n.Kind == yaml.MappingNode && !isEntryMap(n) && hasImports(in.doc) {
		return in.refuse(at + ", because an import can add values to a map: read one value")
	}

	return in.followValue(at, n)
}

// hasImports reports whether doc lists an import. It counts each item, also one
// that the open refuses: an item that does not read must not count as no import.
func hasImports(doc *Document) bool {
	imports := mapGet(doc.root, topImports)

	return imports != nil && len(imports.Content) > 0
}

// latest returns the last position of an expression at or under n.
func (in *blockInputs) latest(n *yaml.Node) int {
	if at, ok := in.last[n]; ok {
		return at
	}

	out := notInOrder
	if at, ok := in.order[n]; ok {
		out = at
	}

	if n.Kind == yaml.MappingNode && !isEntryMap(n) {
		for i := 1; i < len(n.Content); i += pairSize {
			out = max(out, in.latest(n.Content[i]))
		}
	}

	in.last[n] = out

	return out
}

// followValue checks the leaves under n.
func (in *blockInputs) followValue(at string, n *yaml.Node) error {
	if in.seen[n] {
		return nil
	}

	in.seen[n] = true

	if n.Kind == yaml.MappingNode && !isEntryMap(n) {
		for i := 0; i+1 < len(n.Content); i += pairSize {
			if err := in.followValue(at+joinSegments([]string{n.Content[i].Value}), n.Content[i+1]); err != nil {
				return err
			}
		}

		return nil
	}

	if access := mapGet(n, keyEntryAccess); isEntryMap(n) && access != nil && access.Value == AccessWrite {
		return in.refuse(at + ", because its access is write")
	}

	reader, position := in.reader, in.position
	in.reader, in.position = at, notInOrder

	if own, ok := in.order[n]; ok {
		in.position = own
	}

	defer func() { in.reader, in.position = reader, position }()

	return in.follow(n)
}
