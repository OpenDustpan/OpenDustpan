package profile

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// jobSecret is one secret leaf of values that feeds a value of a job.
type jobSecret struct {
	path string
	from fixedProfile
	// text is empty when the tree was computed without the secrets.
	text string
	// derived reports a text that an expression made from the secret at path.
	derived bool
}

// jobMarks are what a value of a job inherits from the paths that it reads.
type jobMarks struct {
	secrets []*jobSecret
	never   bool
}

func (m *jobMarks) add(o jobMarks) {
	for _, s := range o.secrets {
		if !slices.Contains(m.secrets, s) {
			m.secrets = append(m.secrets, s)
		}
	}

	m.never = m.never || o.never
}

// jobLeaf is one value of a job tree. It never changes after it is in a tree.
type jobLeaf struct {
	value any
	marks jobMarks
	final bool
	// unknown reports a value that needs a secret, in a tree that was computed
	// without the secrets.
	unknown bool
	from    fixedProfile
}

// jobNode is one key of a job tree: a leaf, or a map of keys.
//
// The tree merges as JSON Merge Patch does. A plain null removes a key, and it
// also removes the key from each tree that the tree merges into later, so a
// node remembers it in cleared.
type jobNode struct {
	leaf    *jobLeaf
	kids    map[string]*jobNode
	cleared bool
}

func newJobNode() *jobNode { return &jobNode{leaf: nil, kids: map[string]*jobNode{}, cleared: false} }

// removes reports a leaf that removes its key: a plain null. A final null
// stays as a value, so that a narrower profile cannot set the key.
func (l *jobLeaf) removes() bool { return l.value == nil && !l.final && !l.unknown }

// put sets leaf at path, as a merge of a tree that holds only leaf.
func (n *jobNode) put(path []string, leaf *jobLeaf) error {
	src := newJobNode()
	at := src

	for _, seg := range path {
		next := newJobNode()
		at.kids[seg] = next
		at = next
	}

	if leaf.removes() {
		at.cleared = true
	} else {
		at.leaf = leaf
	}

	return n.merge(src, nil, leaf.from.Name)
}

// size is the number of the nodes at and below n.
func (n *jobNode) size() int {
	out := 1
	for _, kid := range n.kids {
		out += kid.size()
	}

	return out
}

// merge merges src into n. A later item wins, a map merges key by key, a list
// or a scalar replaces, and a plain null removes. A replace or a remove of a
// final value fails with ErrFinal, which names the path and both profiles. The
// same revision of the same profile on two paths is not a replace.
func (n *jobNode) merge(src *jobNode, path []string, by Name) error {
	if src.leaf != nil {
		return n.replace(src.leaf, path, by)
	}

	if src.cleared || (n.leaf != nil && len(src.kids) > 0) {
		if err := n.refuseFinal(path, by); err != nil {
			return err
		}

		n.leaf, n.kids, n.cleared = nil, map[string]*jobNode{}, true
	}

	for _, key := range slices.Sorted(maps.Keys(src.kids)) {
		kid := n.kids[key]
		if kid == nil {
			kid = newJobNode()
			n.kids[key] = kid
		}

		if err := kid.merge(src.kids[key], append(slices.Clone(path), key), by); err != nil {
			return err
		}
	}

	return nil
}

// replace sets the leaf of n and removes what is below it.
func (n *jobNode) replace(leaf *jobLeaf, path []string, by Name) error {
	if n.leaf == nil || n.leaf.from != leaf.from {
		if err := n.refuseFinal(path, by); err != nil {
			return err
		}
	}

	n.leaf, n.kids, n.cleared = leaf, map[string]*jobNode{}, false

	return nil
}

// refuseFinal fails when n holds a final value at or below path.
func (n *jobNode) refuseFinal(path []string, by Name) error {
	if n.leaf != nil && n.leaf.final {
		return fmt.Errorf("%w: path %q is final in profile %q and profile %q replaces it",
			ErrFinal, strings.TrimPrefix(joinSegments(path), "."), n.leaf.from.Name, by)
	}

	for _, key := range slices.Sorted(maps.Keys(n.kids)) {
		if err := n.kids[key].refuseFinal(append(slices.Clone(path), key), by); err != nil {
			return err
		}
	}

	return nil
}

// jobRead is what a read of one path finds.
type jobRead struct {
	marks   jobMarks
	exists  bool
	unknown bool
	// leaves is the number of leaves that the read covers.
	leaves int
}

// read finds path in n. The marks are those of each leaf at the path, below it
// and above it: an expression can read below a computed map.
func (n *jobNode) read(path []string) jobRead {
	at := n

	for i, seg := range path {
		if at.leaf != nil {
			exists := at.leaf.unknown ||
				pathExists(map[string]any{"": at.leaf.value}, append([]string{""}, path[i:]...))

			return jobRead{marks: at.leaf.marks, exists: exists, unknown: at.leaf.unknown, leaves: 1}
		}

		if at = at.kids[seg]; at == nil {
			return jobRead{marks: jobMarks{secrets: nil, never: false}, exists: false, unknown: false, leaves: 0}
		}
	}

	out := jobRead{marks: jobMarks{secrets: nil, never: false}, exists: len(path) == 0, unknown: false, leaves: 0}

	at.each(nil, func(_ []string, l *jobLeaf) {
		out.marks.add(l.marks)
		out.exists, out.unknown = true, out.unknown || l.unknown
		out.leaves++
	})

	return out
}

// each calls visit for each leaf at or below n, in the order of the keys.
func (n *jobNode) each(path []string, visit func(path []string, l *jobLeaf)) {
	if n.leaf != nil {
		visit(path, n.leaf)

		return
	}

	for _, key := range slices.Sorted(maps.Keys(n.kids)) {
		n.kids[key].each(append(slices.Clone(path), key), visit)
	}
}

// plain returns the values at and below n with no unknown value, and false for
// a node that holds none.
func (n *jobNode) plain() (any, bool) {
	if n.leaf != nil {
		return n.leaf.value, !n.leaf.unknown
	}

	out := map[string]any{}

	for key, kid := range n.kids {
		if v, ok := kid.plain(); ok {
			out[key] = v
		}
	}

	return out, len(out) > 0
}

// valuesAt returns the environment of an expression with these reads: only the
// values at them. It builds nothing for the rest of the tree, so an expression
// costs what it reads.
func (n *jobNode) valuesAt(reads [][]string) map[string]any {
	part := map[string]any{}

	for _, ref := range reads {
		if len(ref) == 0 {
			v, _ := n.plain()
			if m, ok := v.(map[string]any); ok {
				return m
			}

			return map[string]any{}
		}
	}

	for _, ref := range reads {
		held := slices.ContainsFunc(reads, func(up []string) bool {
			return len(up) < len(ref) && slices.Equal(up, ref[:len(up)])
		})
		if held {
			continue
		}

		at, depth := n, 0
		for depth < len(ref) && at != nil && at.leaf == nil {
			at, depth = at.kids[ref[depth]], depth+1
		}

		if at == nil {
			continue
		}

		if v, ok := at.plain(); ok {
			setNested(part, ref[:depth], v)
		}
	}

	// A leaf above a read can hold more than the read names.
	return valuesAt(part, reads)
}

// overlaps reports whether one of a and b is the other or is above it.
func overlaps(a, b []string) bool {
	n := min(len(a), len(b))

	return slices.Equal(a[:n], b[:n])
}

// exportPath names an export in an error.
func exportPath(path ...string) string { return topExports + "." + strings.Join(path, ".") }
