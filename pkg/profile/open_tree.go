package profile

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
)

// profileTree is the merged values of one profile: its imports in list
// order, then its own values, with each expression of its own tree computed.
// It has the shape of the values, so a merge of a leaf visits only the path of
// the leaf and what the leaf replaces. The tree never changes a leaf, so two
// trees can hold the same one.
type profileTree struct {
	root *treeNode
	// paths is the budget that all trees of one open share.
	paths *pathBudget
	// sets counts the leaves that the tree stored.
	sets int
}

// treeNode is one path of a profileTree. leaf is nil for a path that holds
// only the paths under it.
type treeNode struct {
	leaf *mergeLeaf
	// record holds the marks of the computed values that decide if the path has a leaf.
	// An expression can see that a path is not there, so the marks count for a read of
	// the path and of each map above it. A record stays when its path has no leaf. It is
	// nil for a path that depends on no marked leaf.
	record *leafMarks
	// order is the count of the tree when it stored leaf.
	order    int
	children map[string]*treeNode
}

// newProfileTree returns an empty tree that takes its paths from paths.
func newProfileTree(paths *pathBudget) *profileTree {
	return &profileTree{root: newTreeNode(), paths: paths, sets: 0}
}

// pathBudget counts the paths that the trees of one open can still store. An
// open keeps the tree of each profile that it reads, so a chain of imports
// stores each path of the first profile once for each level.
type pathBudget struct {
	left int
	// text is the bytes that the paths of the own values can still take.
	text int
}

// takeText takes the bytes of path from b, and returns ErrLimit when too few are
// left.
//
// Defense in depth: a document refuses a path above MaxPathBytes. This budget
// does not rely on it: a stored document of another source, or many profiles at
// that limit, cannot fill the memory with the text of their paths.
func (b *pathBudget) takeText(path string) error {
	b.text -= len(path)
	if b.text < 0 {
		return fmt.Errorf("%w: the paths of the profiles have at most %d bytes", ErrLimit, MaxOpenPathBytes)
	}

	return nil
}

// take takes one path from b, and returns ErrLimit when none is left.
func (b *pathBudget) take() error { return b.takeAll(1) }

// takeAll takes n paths from b, and returns ErrLimit when fewer are left.
func (b *pathBudget) takeAll(n int) error {
	if b.left < n {
		return fmt.Errorf("%w: the profiles store at most %d paths together, with the paths of their imports",
			ErrLimit, MaxOpenPaths)
	}

	b.left -= n

	return nil
}

// newTreeNode returns a node with no leaf and no path under it.
func newTreeNode() *treeNode { return &treeNode{leaf: nil, record: nil, order: 0, children: nil} }

// inOrder returns the nodes at and under n that have a leaf, in the order in
// which the tree stored the leaves. For the own values of a profile this is the
// order of the document.
func (n *treeNode) inOrder() []*treeNode {
	nodes := n.appendLeaves(nil)
	slices.SortFunc(nodes, func(a, b *treeNode) int { return cmp.Compare(a.order, b.order) })

	return nodes
}

// appendLeaves appends the nodes at and under n that have a leaf to nodes, in no
// order.
func (n *treeNode) appendLeaves(nodes []*treeNode) []*treeNode {
	if n.leaf != nil {
		nodes = append(nodes, n)
	}

	for _, child := range n.children {
		if child != nil {
			nodes = child.appendLeaves(nodes)
		}
	}

	return nodes
}

// set stores leaf at its path, and keeps the leaves above and under it. It
// returns ErrLimit when the open has no path left.
func (t *profileTree) set(leaf *mergeLeaf) (*treeNode, error) {
	n, err := t.node(leaf.segments)
	if err != nil {
		return nil, err
	}

	t.sets++
	n.leaf, n.order = leaf, t.sets

	return n, nil
}

// node returns the node at segments, and makes it when the tree has none. Each
// node that it makes takes one path from the budget of the open.
func (t *profileTree) node(segments []string) (*treeNode, error) {
	at := t.root

	for _, seg := range segments {
		next := at.children[seg]
		if next == nil {
			if err := t.paths.take(); err != nil {
				return nil, err
			}

			next = newTreeNode()

			if at.children == nil {
				at.children = map[string]*treeNode{}
			}

			at.children[seg] = next
		}

		at = next
	}

	return at, nil
}

// find returns the node at segments, or nil, and the leaves above it.
func (t *profileTree) find(segments []string) (*treeNode, []*mergeLeaf) {
	var above []*mergeLeaf

	at := t.root

	for _, seg := range segments {
		if at.leaf != nil {
			above = append(above, at.leaf)
		}

		at = at.children[seg]
		if at == nil {
			return nil, above
		}
	}

	return at, above
}

// leafAt returns the leaf at segments, or nil.
func (t *profileTree) leafAt(segments []string) *mergeLeaf {
	n, _ := t.find(segments)
	if n == nil {
		return nil
	}

	return n.leaf
}

// merge merges src into t: a later item wins, a map merges key by key, a
// list or a scalar replaces, and a null removes. The null stays in t as a
// removed path, so that it also removes the value of an earlier import when t
// is an import itself. Replacing or removing a final value of another profile
// fails with ErrFinal, which names the path and both profiles. current names
// the profile that merges, for the error.
//
// A merge ends when ctx ends: one import can bring many thousands of leaves, and
// neither the time limit of an open nor a canceled request may wait for them.
//
// The records of src go in before its leaves, so that they mark the values of t that
// the leaves replace, and once more after them, because a leaf of src can remove a
// record of its own tree.
func (t *profileTree) merge(ctx context.Context, src *profileTree, current Profile) error {
	records := src.root.appendRecords(nil, nil)

	for _, rec := range records {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("merge the values of %s: %w", current.Name, err)
		}

		t.touch(rec.segments, rec.marks)
	}

	// The order counts: a document that sets one part of a map and removes
	// another part first replaces a computed map of an import, and then removes
	// nothing from it.
	for _, n := range src.root.inOrder() {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("merge the values of %s: %w", current.Name, err)
		}

		if err := t.mergeLeaf(n.leaf, current); err != nil {
			return err
		}
	}

	for _, rec := range records {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("merge the values of %s: %w", current.Name, err)
		}

		if err := t.record(rec.segments, rec.marks); err != nil {
			return err
		}
	}

	return nil
}

// mergeLeaf merges one leaf into t. A final value in the way fails, and so does
// a null for a part of a computed map.
func (t *profileTree) mergeLeaf(leaf *mergeLeaf, current Profile) error {
	at, above := t.find(leaf.segments)

	for _, old := range above {
		if old.locks(leaf, current) {
			return finalError(leaf.key, old, current)
		}

		// A computed map is one leaf. A null for a part of it would else change
		// nothing, and the value that the author removed would stay.
		if _, isMap := old.value.(map[string]any); isMap && leaf.value == nil {
			return fmt.Errorf("%w: profile %q removes the path %q, which is a part of the computed map %q",
				ErrInvalid, current.Name, leaf.key, old.key)
		}
	}

	if at != nil {
		for _, old := range at.inOrder() {
			if old.leaf.locks(leaf, current) {
				return finalError(leaf.key, old.leaf, current)
			}
		}
	}

	return t.replace(leaf)
}

// replace stores leaf in the place of the leaves at, under and above it, and updates the
// records.
func (t *profileTree) replace(leaf *mergeLeaf) error {
	// A value removes the leaves above it, and a null does not. When a secret decides
	// which one leaf is, it decides if these leaves are there.
	varies := leaf.computed && leaf.marks() != noMarks()
	if varies {
		t.touchAbove(leaf.segments, leaf.marks())
	}

	// A leaf above is a scalar or a list, never a map, so a map under it
	// replaces it. A null removes nothing from a scalar.
	if leaf.value != nil {
		t.clearAbove(leaf.segments)
	}

	// The value is there whatever the secrets are, so each path above it is a map.
	if leaf.value != nil && !varies && !leaf.optional {
		t.clearRecordsAbove(leaf.segments)
	}

	n, err := t.set(leaf)
	if err != nil {
		return err
	}

	if leaf.optional {
		// Without leaf, the other leaves stay. The merge marked them.
		n.dropLeavesUnder()

		return nil
	}

	// The leaf is there whatever the secrets are, and a null hides the old values at and
	// under its path as a value does.
	n.children, n.record = nil, nil

	return nil
}

// dropLeavesUnder removes the leaves under n, and keeps the paths with a record.
func (n *treeNode) dropLeavesUnder() {
	for key, child := range n.children {
		child.leaf = nil
		child.dropLeavesUnder()

		if child.record == nil && len(child.children) == 0 {
			delete(n.children, key)
		}
	}
}

// treeRecord is one record of a tree with its path.
type treeRecord struct {
	segments []string
	marks    leafMarks
}

// appendRecords appends the records at and under n to records, in no order: the marks of
// a merge are the same for each order. segments is the path of n.
func (n *treeNode) appendRecords(records []treeRecord, segments []string) []treeRecord {
	if n.record != nil {
		records = append(records, treeRecord{segments: slices.Clone(segments), marks: *n.record})
	}

	for key, child := range n.children {
		records = child.appendRecords(records, append(segments, key))
	}

	return records
}

// record adds marks to the record at segments.
func (t *profileTree) record(segments []string, marks leafMarks) error {
	n, err := t.node(segments)
	if err != nil {
		return err
	}

	n.addRecord(marks)

	return nil
}

// addRecord adds marks to the record of n.
func (n *treeNode) addRecord(marks leafMarks) {
	if n.record != nil {
		marks = marks.and(*n.record)
	}

	n.record = &marks
}

// touch adds marks to each leaf and record at, under and above segments, and gives each
// of these leaves a record with marks. A leaf that is at segments for one value of the
// secret, and not for another one, removes those leaves. So their presence tells
// something about the secret, and the record stays when the leaf is gone.
func (t *profileTree) touch(segments []string, marks leafMarks) {
	if at := t.touchAbove(segments, marks); at != nil {
		at.touchUnder(marks)
	}
}

// touchAbove is touch for the leaves and records above segments only. It returns the
// node at segments, or nil.
func (t *profileTree) touchAbove(segments []string, marks leafMarks) *treeNode {
	at := t.root

	for _, seg := range segments {
		at.touchHere(marks)

		at = at.children[seg]
		if at == nil {
			return nil
		}
	}

	return at
}

// touchHere is touch for n only.
func (n *treeNode) touchHere(marks leafMarks) {
	if n.leaf != nil {
		n.leaf = n.leaf.with(marks)
	}

	if n.leaf != nil || n.record != nil {
		n.addRecord(marks)
	}
}

// touchUnder is touch for n and the nodes under it.
func (n *treeNode) touchUnder(marks leafMarks) {
	n.touchHere(marks)

	for _, child := range n.children {
		child.touchUnder(marks)
	}
}

// neverStoreAt reports whether the value at segments is a never-store value, or whether
// a never-store value decides if there is a value.
func (t *profileTree) neverStoreAt(segments []string) bool {
	at, above := t.root, false

	for _, seg := range segments {
		above = above || at.neverStore()

		at = at.children[seg]
		if at == nil {
			return above
		}
	}

	return at.neverStore() || (at.leaf == nil && above)
}

// neverStore reports whether the leaf or the record of n has the never-store mark.
func (n *treeNode) neverStore() bool {
	return n.leaf != nil && n.leaf.never || n.record != nil && n.record.never
}

// clearRecordsAbove removes each record above segments.
func (t *profileTree) clearRecordsAbove(segments []string) {
	at := t.root

	for _, seg := range segments {
		at.record = nil

		at = at.children[seg]
		if at == nil {
			return
		}
	}
}

// clearAbove removes each leaf above segments.
func (t *profileTree) clearAbove(segments []string) {
	at := t.root

	for _, seg := range segments {
		at.leaf = nil

		at = at.children[seg]
		if at == nil {
			return
		}
	}
}

// locks reports whether l is a final value that leaf must not replace or
// remove when the profile current merges it.
func (l *mergeLeaf) locks(leaf *mergeLeaf, current Profile) bool {
	return l.final && l.from != current.ID && !l.sameSource(leaf)
}

// sameSource reports whether other is the same leaf of the same revision: two
// imports can reach one profile, and its final value then meets itself.
func (l *mergeLeaf) sameSource(other *mergeLeaf) bool {
	return l.from == other.from && l.fromRev == other.fromRev && l.key == other.key
}

// finalError names the refusal of a final value.
func finalError(key string, old *mergeLeaf, current Profile) error {
	return fmt.Errorf("%w: path %q is final in profile %q and profile %q replaces it",
		ErrFinal, key, old.fromName, current.Name)
}

// treeRead is the part of a tree that an expression reads: the values, nested
// from the root, and the marks of each leaf that gives a part of them.
type treeRead struct {
	values map[string]any
	marks  leafMarks
}

// leafMarks are the marks of a value: of one leaf, or of all the leaves of a read.
type leafMarks struct {
	secret bool
	never  bool
	reach  reach
}

// noMarks returns the marks of a plain value.
func noMarks() leafMarks { return leafMarks{secret: false, never: false, reach: everyJob()} }

// and returns the marks of a value that is made from a value of m and a value of o.
func (m leafMarks) and(o leafMarks) leafMarks {
	return leafMarks{secret: m.secret || o.secret, never: m.never || o.never, reach: m.reach.and(o.reach)}
}

// marks returns the marks of one leaf.
func (l *mergeLeaf) marks() leafMarks {
	return leafMarks{secret: l.secret, never: l.never, reach: l.reach}
}

// with returns a copy of l with the marks m too, for a secret that decides if the tree
// has l. Another tree can hold l, so l stays as it is.
func (l *mergeLeaf) with(m leafMarks) *mergeLeaf {
	both, out := l.marks().and(m), *l
	out.secret, out.never, out.reach, out.optional = both.secret, both.never, both.reach, true

	return &out
}

// at returns the values at reads and nothing else, with the marks of each leaf and
// record at, under or above a read. When a read has no value, it returns that read.
//
// One function gives the values and their marks, so a value cannot come without
// its mark.
func (t *profileTree) at(reads [][]string) (treeRead, []string) {
	got := treeRead{values: map[string]any{}, marks: noMarks()}

	// A read sorts directly before the reads under it, and holds them. So each
	// value is copied once, for any number of reads.
	var held []string

	first := true

	for _, ref := range slices.SortedFunc(slices.Values(reads), slices.Compare) {
		if !first && len(held) <= len(ref) && slices.Equal(held, ref[:len(held)]) {
			if !pathExists(got.values, ref) {
				return got, ref
			}

			continue
		}

		value, ok := t.read(ref, &got.marks)
		if !ok {
			return got, ref
		}

		root, isMap := value.(map[string]any)

		switch {
		case len(ref) > 0:
			setNested(got.values, ref, value)
		case isMap:
			got.values = root
		default:
			return got, ref
		}

		held, first = ref, false
	}

	return got, nil
}

// read returns a copy of the value at ref, and adds its marks to marks. A leaf at or
// above ref gives the whole value, so only its marks count. A leaf above ref is a
// computed map that ref reads a part of. With no such leaf, the marks of each leaf under
// ref count, and of each record at, under and above it.
func (t *profileTree) read(ref []string, marks *leafMarks) (any, bool) {
	at, records := t.root, noMarks()

	for n, seg := range ref {
		if at.leaf != nil {
			*marks = marks.and(at.leaf.marks())

			return valueUnder(at.leaf.value, ref[n:])
		}

		if at.record != nil {
			records = records.and(*at.record)
		}

		at = at.children[seg]
		if at == nil {
			return nil, false
		}
	}

	if at.leaf != nil {
		*marks = marks.and(at.leaf.marks())

		return at.value()
	}

	*marks = marks.and(at.addMarks(records))

	value, ok := at.value()
	if !ok && len(ref) == 0 {
		return map[string]any{}, true
	}

	return value, ok
}

// addMarks returns marks with the marks of each leaf and record at and under n.
func (n *treeNode) addMarks(marks leafMarks) leafMarks {
	if n.leaf != nil {
		marks = marks.and(n.leaf.marks())
	}

	if n.record != nil {
		marks = marks.and(*n.record)
	}

	for _, child := range n.children {
		marks = child.addMarks(marks)
	}

	return marks
}

// value returns the value of n: its leaf, or a map of the values under it. A
// removed path has none.
func (n *treeNode) value() (any, bool) {
	if n.leaf != nil {
		return n.leaf.value, n.leaf.value != nil
	}

	out := make(map[string]any, len(n.children))

	for key, child := range n.children {
		if child == nil {
			continue
		}

		if value, ok := child.value(); ok {
			out[key] = value
		}
	}

	return out, len(out) > 0
}

// valueUnder returns the value at ref in value.
func valueUnder(value any, ref []string) (any, bool) {
	for _, seg := range ref {
		level, ok := value.(map[string]any)
		if !ok {
			return nil, false
		}

		value, ok = level[seg]
		if !ok {
			return nil, false
		}
	}

	return value, true
}

// pathExists reports whether ref resolves in values.
func pathExists(values map[string]any, ref []string) bool {
	_, ok := valueUnder(values, ref)

	return ok
}

// setNested sets segments to value in root, making maps on the way.
func setNested(root map[string]any, segments []string, value any) {
	current := root

	for _, seg := range segments[:len(segments)-1] {
		next, ok := current[seg].(map[string]any)
		if !ok {
			next = map[string]any{}
			current[seg] = next
		}

		current = next
	}

	current[segments[len(segments)-1]] = value
}

// joinRef joins path segments for an error.
func joinRef(ref []string) string {
	if len(ref) == 0 {
		return "values"
	}

	return "values." + strings.Join(ref, ".")
}
