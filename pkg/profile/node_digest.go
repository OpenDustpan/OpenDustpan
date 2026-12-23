package profile

import (
	"crypto/sha256"
	"fmt"
	"slices"

	"go.yaml.in/yaml/v3"
)

// digest identifies the keys and the values of a node. The zero value is no node.
type digest [sha256.Size]byte

// nodeDigests computes the digest of nodes. It keeps the digest of each node, so many
// compares of nodes that lie in each other cost one walk.
type nodeDigests map[*yaml.Node]digest

// of returns the digest of n. Two nodes share one only when they hold the same keys
// and values in the same order. Comments, spacing and the quotes around a text are no
// part of it. Each form of a null value is the same value. Each form of a null key is
// another key, because an open uses the text of a key.
func (d nodeDigests) of(n *yaml.Node) digest {
	if n == nil {
		return digest{}
	}

	if got, ok := d[n]; ok {
		return got
	}

	value := n.Value
	// Only the forms of a null are the same. A tag can mark other text as a null,
	// and a reader of the text sees the difference.
	if n.ShortTag() == tagNull && slices.Contains([]string{"~", "null", "Null", "NULL"}, value) {
		value = ""
	}

	out := d.sum(n, value)
	d[n] = out

	return out
}

// sum returns the digest of n with value as its text.
func (d nodeDigests) sum(n *yaml.Node, value string) digest {
	tag := n.ShortTag()

	// The length before each text and the number of the children keep two different
	// nodes from one input, whatever characters a document writes in a tag.
	sum := sha256.New()
	sum.Write(fmt.Appendf(nil, "%d %d:%s %d:%s %d\n", n.Kind, len(tag), tag, len(value), value, len(n.Content)))

	for i, c := range n.Content {
		child := digest{}
		if n.Kind == yaml.MappingNode && i%pairSize == 0 {
			child = d.sum(c, c.Value)
		} else {
			child = d.of(c)
		}

		sum.Write(child[:])
	}

	return digest(sum.Sum(nil))
}

// minIndexed is the number of keys from which a map gets an index.
const minIndexed = 16

// nodeIndex holds the keys of the large maps of a document. A document can have
// thousands of reads into one map, and a search of the map for each read is slow.
type nodeIndex map[*yaml.Node]map[string]*yaml.Node

// add puts the large maps at and under n into x. An entry map has no path below it, so
// it gets no index.
func (x nodeIndex) add(n *yaml.Node) {
	if n == nil || n.Kind != yaml.MappingNode || isEntryMap(n) {
		return
	}

	large := len(n.Content)/pairSize >= minIndexed
	keys := map[string]*yaml.Node{}

	for i := 0; i+1 < len(n.Content); i += pairSize {
		if large {
			keys[n.Content[i].Value] = n.Content[i+1]
		}

		x.add(n.Content[i+1])
	}

	if large {
		x[n] = keys
	}
}

// child returns the node at key of the map n, and false when n has no paths below it.
func (x nodeIndex) child(n *yaml.Node, key string) (*yaml.Node, bool) {
	if keys, ok := x[n]; ok {
		return keys[key], true
	}

	if n == nil || n.Kind != yaml.MappingNode || isEntryMap(n) {
		return nil, false
	}

	return mapGet(n, key), true
}
