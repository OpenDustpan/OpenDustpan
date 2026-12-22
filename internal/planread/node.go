package planread

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/pkg/changeorder"
)

const (
	// maxDepth is the deepest path that Compare lists. A value below it shows
	// as a part of the value at that depth.
	maxDepth = 32
	// maxPath is the longest path that Compare lists, in bytes. A longer path
	// shows as a part of the value above it.
	maxPath = 1024
	// MaxShown is the longest value that a summary shows, in bytes.
	MaxShown = 16 << 10
	// MaxValues is the most values that a summary lists for one change.
	MaxValues = 200
)

// nodeState is what a Node holds.
type nodeState uint8

const (
	// nodeMasked is the zero value, so a Node that nobody classified is masked.
	nodeMasked nodeState = iota
	nodeAbsent
	nodeUnknown
	nodeScalar
	nodeObject
	nodeList
)

// Node is one classified value of one side of a resource change. The zero
// value is masked.
type Node struct {
	state  nodeState
	reason changeorder.MaskReason
	// text is the JSON text of a scalar. A masked node keeps the text of its
	// value here only to compare it with the other side, and no method returns
	// it.
	text   string
	fields map[string]*Node
	items  []*Node
}

// Absent returns the node of a side that has no value.
func Absent() *Node {
	return newNode(nodeAbsent)
}

// Unknown returns the node of a value that the plan leaves open.
func Unknown() *Node {
	return newNode(nodeUnknown)
}

// SensitiveUnknown returns the node of a value that the plan leaves open and
// that the tool marks as sensitive. It also masks the other side.
func SensitiveUnknown() *Node {
	n := newNode(nodeUnknown)
	n.reason = changeorder.MaskSensitive

	return n
}

// Masked returns the node of a masked value. Compare uses value only to see
// whether the two sides differ.
func Masked(reason changeorder.MaskReason, value any) *Node {
	n := newNode(nodeMasked)
	n.reason = reason
	n.text = textOf(value)

	return n
}

// Scalar returns the node of a value that a person can read: a text, a number,
// a boolean or a null.
func Scalar(value any) *Node {
	if value == nil {
		return Absent()
	}

	n := newNode(nodeScalar)
	n.text = textOf(value)

	return n
}

// Object returns the node of an object.
func Object(fields map[string]*Node) *Node {
	n := newNode(nodeObject)
	n.fields = fields

	return n
}

// List returns the node of a list.
func List(items []*Node) *Node {
	n := newNode(nodeList)
	n.items = items

	return n
}

// newNode returns a node with only its state.
func newNode(state nodeState) *Node {
	return &Node{state: state, reason: "", text: "", fields: nil, items: nil}
}

// textOf returns the JSON text of a decoded value. The keys of an object are
// in order, so equal values have equal texts.
func textOf(value any) string {
	text, err := json.Marshal(value)
	if err != nil {
		// A value that came from a JSON decode always has a JSON text.
		return ""
	}

	return string(text)
}

// Values is the result of Compare.
type Values struct {
	List    []changeorder.ValueChange
	Unknown int
	Omitted int
}

// Compare returns the values that differ between the two sides, and each value
// that a side leaves unknown. The unknown values come first. It lists at most
// MaxValues of them and counts each one.
func Compare(before, after *Node) Values {
	c := comparer{open: nil, known: nil, openCount: 0, knownCount: 0}
	c.walk("", 0, before, after)

	list := slices.Concat(c.open, c.known)
	list = list[:min(len(list), MaxValues)]

	return Values{
		List:    slices.Clip(list),
		Unknown: c.openCount,
		Omitted: c.openCount + c.knownCount - len(list),
	}
}

// comparer collects the values that differ. Each list stops at MaxValues, so
// the memory does not grow with the change.
type comparer struct {
	open, known           []changeorder.ValueChange
	openCount, knownCount int
}

// walk compares two nodes at one path.
func (c *comparer) walk(path string, depth int, before, after *Node) {
	if keys, ok := sharedKeys(path, depth, before, after); ok {
		for _, key := range keys {
			c.walk(path+"/"+escape(key), depth+1, before.field(key), after.field(key))
		}

		return
	}

	if count, ok := sharedItems(path, depth, before, after); ok {
		for i := range count {
			c.walk(path+"/"+strconv.Itoa(i), depth+1, before.item(i), after.item(i))
		}

		return
	}

	c.leaf(path, before, after)
}

// leaf records one path when its two sides differ, when a side is unknown, or
// when the plan does not tell whether they differ.
func (c *comparer) leaf(path string, before, after *Node) {
	b, a := before.inspect(), after.inspect()
	open := b.unknown || a.unknown

	if !open && !b.notStored && !a.notStored && before.equal(after) {
		return
	}

	// One masked side masks both: the other side is the same value at another
	// time, or gives a part of it away.
	reason := b.reason
	if reason == "" {
		reason = a.reason
	}

	list, count := &c.known, &c.knownCount
	if open {
		list, count = &c.open, &c.openCount
	}

	*count++

	if len(*list) < MaxValues {
		*list = append(*list, changeorder.ValueChange{
			Path: path, Before: before.show(b, reason), After: after.show(a, reason),
		})
	}
}

// equal reports whether n and other hold the same value. A masked value is
// never equal to no value: the mask can stand for a value that the reader could
// not read.
func (n *Node) equal(other *Node) bool {
	if n.state == nodeMasked && other.state == nodeAbsent || n.state == nodeAbsent && other.state == nodeMasked {
		return false
	}

	return n.compareText() == other.compareText()
}

// inspection is what a node and all nodes below it hold.
type inspection struct {
	unknown, notStored bool
	reason             changeorder.MaskReason
}

// inspect looks at n and each node below it.
func (n *Node) inspect() inspection {
	out := inspection{unknown: n.state == nodeUnknown, notStored: false, reason: n.reason}

	if n.state == nodeMasked {
		if out.reason == "" {
			out.reason = changeorder.MaskUnclassified
		}

		out.notStored = out.reason == changeorder.MaskNotStored
	}

	for child := range n.children() {
		in := child.inspect()
		out.unknown = out.unknown || in.unknown
		out.notStored = out.notStored || in.notStored

		if out.reason == "" {
			out.reason = in.reason
		}
	}

	return out
}

// children iterates over the nodes directly below n. The order of the fields
// of an object is the order of their keys, so that a result does not change
// between two reads.
func (n *Node) children() func(yield func(*Node) bool) {
	return func(yield func(*Node) bool) {
		for _, key := range sortedKeys(n.fields) {
			if !yield(n.field(key)) {
				return
			}
		}

		for i := range n.items {
			if !yield(n.item(i)) {
				return
			}
		}
	}
}

// show returns the side n of a path. reason is not empty when one of the two
// sides is masked, and then no side shows its value.
func (n *Node) show(in inspection, reason changeorder.MaskReason) changeorder.PlanValue {
	switch {
	case in.unknown:
		return changeorder.UnknownValue()
	case n.state == nodeAbsent:
		return changeorder.AbsentValue()
	case reason != "":
		return changeorder.MaskedValue(reason)
	}

	text := n.compareText()
	if len(text) > MaxShown {
		return changeorder.OmittedValue(len(text))
	}

	return changeorder.ShownValue(json.RawMessage(text))
}

// compareText returns the JSON text of n and all nodes below it. The caller
// shows it only when inspect finds no mask.
func (n *Node) compareText() string {
	var b strings.Builder

	n.write(&b)

	return b.String()
}

// write adds the JSON text of n to b.
func (n *Node) write(b *strings.Builder) {
	switch n.state { //nolint:exhaustive // an absent and an unknown node have no text, so they are in the default
	case nodeMasked, nodeScalar:
		b.WriteString(n.text)
	case nodeObject:
		b.WriteByte('{')

		for i, key := range sortedKeys(n.fields) {
			if i > 0 {
				b.WriteByte(',')
			}

			b.WriteString(textOf(key))
			b.WriteByte(':')
			n.field(key).write(b)
		}

		b.WriteByte('}')
	case nodeList:
		b.WriteByte('[')

		for i := range n.items {
			if i > 0 {
				b.WriteByte(',')
			}

			n.item(i).write(b)
		}

		b.WriteByte(']')
	default:
		b.WriteString("null")
	}
}

// field returns the field key of n, or an absent node.
func (n *Node) field(key string) *Node {
	if child := n.fields[key]; child != nil {
		return child
	}

	return Absent()
}

// item returns the item i of n, or an absent node.
func (n *Node) item(i int) *Node {
	if i < len(n.items) && n.items[i] != nil {
		return n.items[i]
	}

	return Absent()
}

// sharedKeys returns the keys to compare one by one. It returns false when the
// two nodes compare as one value: a side is not an object, no side has a
// field, or a path below is too deep or too long.
func sharedKeys(path string, depth int, before, after *Node) ([]string, bool) {
	if !pairOf(nodeObject, before, after) || depth >= maxDepth {
		return nil, false
	}

	keys := sortedKeys(before.fields)
	for key := range after.fields {
		if _, both := before.fields[key]; !both {
			keys = append(keys, key)
		}
	}

	slices.Sort(keys)

	for _, key := range keys {
		if len(path)+1+len(escape(key)) > maxPath {
			return nil, false
		}
	}

	return keys, len(keys) > 0
}

// sharedItems returns the count of the items to compare one by one, with the
// rules of sharedKeys.
func sharedItems(path string, depth int, before, after *Node) (int, bool) {
	if !pairOf(nodeList, before, after) || depth >= maxDepth {
		return 0, false
	}

	count := max(len(before.items), len(after.items))
	if len(path)+1+len(strconv.Itoa(count)) > maxPath {
		return 0, false
	}

	return count, count > 0
}

// pairOf reports whether one node has the state and the other has the same
// state or is absent.
func pairOf(state nodeState, a, b *Node) bool {
	return a.state == state && (b.state == state || b.state == nodeAbsent) ||
		b.state == state && a.state == nodeAbsent
}

// sortedKeys returns the keys of fields in order.
func sortedKeys(fields map[string]*Node) []string {
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}

	slices.Sort(keys)

	return keys
}

// escape returns key as one step of a JSON pointer.
func escape(key string) string {
	return strings.NewReplacer("~", "~0", "/", "~1").Replace(key)
}
