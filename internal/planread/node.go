package planread

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/internal/plansummary"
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
	reason plansummary.MaskReason
	// opaque is true when the plan does not tell whether the value, or a part
	// of it, changes.
	opaque bool
	// unreadable is true when the plan should hold the value, or a part of it,
	// and does not.
	unreadable bool
	// open counts the unknown values in the node.
	open int
	// known is true when the plan holds a value, or a part of one, that is not
	// null. An object of which each field is unknown or null holds none.
	known bool
	// digest is the hash of the value, also of a masked one. Two nodes with
	// one digest hold the same value.
	digest Digest
	// size is the length of the JSON text. text holds that text for a scalar
	// that is not masked and not above MaxShown.
	size   int
	text   string
	fields map[string]*Node
	items  []*Node
}

// Absent returns the node of a side that has no value.
func Absent() *Node {
	n := newNode(nodeAbsent)
	n.digest, n.size = DigestOf(nil), len("null")

	return n
}

// Unknown returns the node of a value that the plan leaves open at count
// places.
func Unknown(count int) *Node {
	n := newNode(nodeUnknown)
	n.open = max(count, 1)

	return n
}

// SensitiveUnknown returns the node of a value that the plan leaves open at
// count places and that the reader masks. It also masks the other side.
func SensitiveUnknown(count int) *Node {
	n := Unknown(count)
	n.reason = plansummary.MaskSensitive

	return n
}

// MaskedUnknown returns the node of a value that the reader masks for reason
// and that the plan leaves open at count places. known says that the plan holds
// another part of the value, so that the summary can say that it hides one.
func MaskedUnknown(reason plansummary.MaskReason, count int, known bool) *Node {
	n := Unknown(count)
	n.reason = reason
	n.known = known

	return n
}

// Masked returns the node of a masked value. The node keeps only a hash of
// value, to see whether the two sides differ.
func Masked(reason plansummary.MaskReason, value any) *Node {
	return MaskedWith(reason, value, HoldsKnown(value))
}

// MaskedWith is Masked for a value in which a tool writes constants of its own.
// known says whether value holds something apart from those constants.
func MaskedWith(reason plansummary.MaskReason, value any, known bool) *Node {
	n := newNode(nodeMasked)
	n.reason = reason
	n.digest = DigestOf(value)
	n.opaque = reason == plansummary.MaskNotStored
	n.known = known && !n.opaque

	return n
}

// HoldsKnown reports whether value holds something that is not null. An object
// or a list that is empty, or holds only nulls, holds nothing.
func HoldsKnown(value any) bool {
	switch v := value.(type) {
	case map[string]any:
		for _, item := range v {
			if HoldsKnown(item) {
				return true
			}
		}

		return false
	case []any:
		return slices.ContainsFunc(v, HoldsKnown)
	default:
		return v != nil
	}
}

// Unreadable returns the node of a value that the plan should hold and does
// not. It differs from each other node, so Compare always lists it.
func Unreadable() *Node {
	n := Masked(plansummary.MaskUnclassified, nil)
	n.unreadable = true

	return n
}

// Scalar returns the node of a value that a person can read: a text, a number,
// a boolean or a null.
func Scalar(value any) *Node {
	if value == nil {
		return Absent()
	}

	n := newNode(nodeScalar)
	n.known = true
	n.digest = DigestOf(value)

	// The JSON text of a long text can take many times its size, and nobody
	// sees it.
	if text, ok := value.(string); ok && len(text) > MaxShown {
		n.size = len(text) + len(`""`)

		return n
	}

	n.text = textOf(value)
	n.size = len(n.text)

	if n.size > MaxShown {
		n.text = ""
	}

	return n
}

// Constant returns the node of a text that a tool always writes, for example the
// mark of a kind of value. A person can read it, but it is no part of the value
// around it, so Known does not count it.
func Constant(text string) *Node {
	n := Scalar(text)
	n.known = false

	return n
}

// Object returns the node of an object.
func Object(fields map[string]*Node) *Node {
	n := newNode(nodeObject)
	n.fields = fields
	n.size = len("{}") + max(len(fields)-1, 0)

	sum := newDigest(tagObject)

	for _, key := range sortedKeys(fields) {
		child := n.field(key)
		sum.key(key)
		sum.child(child.digest)
		n.size += keySize(key) + child.size
		n.take(child)
	}

	n.digest = sum.done()

	return n
}

// List returns the node of a list.
func List(items []*Node) *Node {
	n := newNode(nodeList)
	n.items = items
	n.size = len("[]") + max(len(items)-1, 0)

	sum := newDigest(tagList)

	for i := range items {
		child := n.item(i)
		sum.child(child.digest)
		n.size += child.size
		n.take(child)
	}

	n.digest = sum.done()

	return n
}

// Digest returns the hash of the value of n. It is the DigestOf the value when
// n holds no unknown value.
func (n *Node) Digest() Digest {
	return n.digest
}

// Hidden returns n as one masked value, with no work on the parts of n again. A
// value with an unknown part stays unknown, so that a mask never hides that the
// plan leaves something open.
func (n *Node) Hidden() *Node {
	if n.open > 0 {
		return MaskedUnknown(plansummary.MaskSensitive, n.open, n.known)
	}

	out := newNode(nodeMasked)
	out.reason = plansummary.MaskSensitive
	out.digest, out.opaque, out.unreadable, out.known = n.digest, n.opaque, n.unreadable, n.known

	return out
}

// Known reports whether the plan holds a value of n, or a part of one, that is
// not null.
func (n *Node) Known() bool {
	return n.known
}

// take adds to n what its child holds.
func (n *Node) take(child *Node) {
	n.open += child.open
	n.known = n.known || child.known
	n.opaque = n.opaque || child.opaque
	n.unreadable = n.unreadable || child.unreadable

	if n.reason == "" {
		n.reason = child.mask()
	}
}

// mask returns why n or a node below it is masked, or empty.
func (n *Node) mask() plansummary.MaskReason {
	if n.state == nodeMasked && n.reason == "" {
		return plansummary.MaskUnclassified
	}

	return n.reason
}

// newNode returns a node with only its state.
func newNode(state nodeState) *Node {
	return &Node{
		state:      state,
		reason:     "",
		opaque:     false,
		unreadable: false,
		open:       0,
		known:      false,
		digest:     Digest{},
		size:       0,
		text:       "",
		fields:     nil,
		items:      nil,
	}
}

// keySize returns the length of the JSON text of a key and its colon.
func keySize(key string) int {
	if len(key) > MaxShown {
		return len(key) + len(`"":`)
	}

	return len(textOf(key)) + len(":")
}

// textOf returns the JSON text of a scalar or a key. It does not escape the
// characters of HTML: the answer is JSON, and an escape takes six bytes.
func textOf(value any) string {
	var b strings.Builder

	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)

	if err := enc.Encode(value); err != nil {
		// A value that came from a JSON decode always has a JSON text.
		return ""
	}

	return strings.TrimSuffix(b.String(), "\n")
}

// Values is the result of Compare.
type Values struct {
	List []plansummary.ValueChange
	// Differs is true when a value differs or is unknown. It is false when the
	// list holds only values for which the plan does not tell.
	Differs bool
	Unknown int
	Omitted int
}

// Compare returns the values that differ between the two sides, and each value
// that a side leaves unknown. The unknown values come first, and then the values
// for which the plan does not tell, because they can also be unknown. It lists
// at most MaxValues of them and counts each one.
func Compare(before, after *Node) Values {
	c := comparer{open: nil, untold: nil, known: nil, count: 0, unknown: 0, differs: false}
	c.walk("", 0, before, after)

	list := slices.Concat(c.open, c.untold, c.known)
	list = list[:min(len(list), MaxValues)]

	return Values{
		List:    slices.Clip(list),
		Differs: c.differs,
		Unknown: c.unknown,
		Omitted: c.count - len(list),
	}
}

// comparer collects the values that differ. Each list stops at MaxValues, so
// the memory does not grow with the change.
type comparer struct {
	open, untold, known []plansummary.ValueChange
	count               int
	// unknown counts the unknown values. One path can hold more than one, when
	// Compare does not list the paths below it.
	unknown int
	differs bool
}

// walk compares two nodes at one path.
func (c *comparer) walk(path string, depth int, before, after *Node) {
	listed := c.count

	if keys, ok := sharedKeys(path, depth, before, after); ok {
		for _, key := range keys {
			c.walk(path+"/"+escape(key), depth+1, before.field(key), after.field(key))
		}
	} else if count, ok := sharedItems(path, depth, before, after); ok {
		for i := range count {
			c.walk(path+"/"+strconv.Itoa(i), depth+1, before.item(i), after.item(i))
		}
	}

	// A list that gets a null item differs, and no path below it does: no item
	// and a null item look the same there.
	if c.count == listed {
		c.leaf(path, before, after)
	}
}

// leaf records one path when its two sides differ, when a side is unknown, or
// when the plan does not tell whether they differ.
func (c *comparer) leaf(path string, before, after *Node) {
	unknown := max(before.open, after.open)
	differs := unknown > 0 || before.unreadable || after.unreadable || !before.equal(after)

	if !differs && !before.opaque && !after.opaque {
		return
	}

	c.differs = c.differs || differs

	// One masked side masks both: the other side is the same value at another
	// time, or gives a part of it away.
	reason := before.mask()
	if reason == "" {
		reason = after.mask()
	}

	list := c.listFor(unknown > 0, before.opaque || after.opaque)
	c.count++
	c.unknown += unknown

	if len(*list) < MaxValues {
		*list = append(*list, plansummary.ValueChange{
			Path: path, Before: before.show(reason), After: after.show(reason),
		})
	}
}

// listFor returns the list of a value that a side leaves unknown, or for which
// the plan does not tell.
func (c *comparer) listFor(unknown, opaque bool) *[]plansummary.ValueChange {
	switch {
	case unknown:
		return &c.open
	case opaque:
		return &c.untold
	default:
		return &c.known
	}
}

// equal reports whether n and other hold the same value. A masked value is
// never equal to no value: the mask can stand for a value that the reader could
// not read.
func (n *Node) equal(other *Node) bool {
	if n.state == nodeMasked && other.state == nodeAbsent || n.state == nodeAbsent && other.state == nodeMasked {
		return false
	}

	return n.digest == other.digest
}

// unknownReason returns why the unknown side n is masked. other is the reason of
// the path. The own reason of n comes first. A value that the tool left out of
// the plan on the other side is sensitive on this side.
func (n *Node) unknownReason(other plansummary.MaskReason) plansummary.MaskReason {
	reason := n.mask()
	if reason == "" {
		reason = other
	}

	if reason == plansummary.MaskNotStored {
		return plansummary.MaskSensitive
	}

	return reason
}

// show returns the side n of a path. reason is not empty when one of the two
// sides is masked, and then no side shows its value.
func (n *Node) show(reason plansummary.MaskReason) plansummary.PlanValue {
	switch {
	case n.open > 0 && reason != "":
		return plansummary.MaskedUnknownValue(n.unknownReason(reason), n.known)
	case n.open > 0:
		return plansummary.UnknownValue(n.known)
	case n.state == nodeAbsent:
		return plansummary.AbsentValue()
	case reason != "":
		return plansummary.MaskedValue(reason)
	case n.size > MaxShown:
		return plansummary.OmittedValue(n.size)
	}

	var b strings.Builder

	n.write(&b)

	return plansummary.ShownValue(json.RawMessage(b.String()))
}

// write adds the JSON text of n to b. The caller made sure that n has no mask
// and is not above MaxShown.
func (n *Node) write(b *strings.Builder) {
	switch n.state {
	case nodeScalar:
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
	case nodeMasked, nodeAbsent, nodeUnknown:
		b.WriteString("null")
	default:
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
	return strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
}
