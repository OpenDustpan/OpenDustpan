package planread

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"hash"
	"maps"
	"slices"
)

// Digest is the SHA-256 of one decoded JSON value. Two values have one digest
// only when they are equal, with the same type and, for a number, the same
// text.
type Digest [sha256.Size]byte

// The tags of the kinds of a value. A hash starts with its tag, so values of
// two kinds never have one digest.
const (
	tagNull   = 'z'
	tagBool   = 'b'
	tagNumber = 'n'
	tagText   = 's'
	tagObject = 'o'
	tagList   = 'l'
)

// hasher builds the digest of one value.
type hasher struct {
	sum hash.Hash
}

// newDigest starts the digest of a value of the kind tag.
func newDigest(tag byte) hasher {
	h := hasher{sum: sha256.New()}
	h.sum.Write([]byte{tag})

	return h
}

// key adds the key of a field, with its length first, so that the end of a key
// is never a part of the value after it.
func (h hasher) key(key string) {
	h.sum.Write(binary.BigEndian.AppendUint64(nil, uint64(len(key))))
	h.text(key)
}

// text adds a text.
func (h hasher) text(text string) {
	h.sum.Write([]byte(text))
}

// child adds the digest of a value below this one.
func (h hasher) child(d Digest) {
	h.sum.Write(d[:])
}

// done returns the digest.
func (h hasher) done() Digest {
	return Digest(h.sum.Sum(nil))
}

// DigestOf returns the digest of a decoded JSON value.
func DigestOf(value any) Digest {
	return Digests(value, func(any, Digest) {})
}

// Digests returns the digest of a decoded JSON value. It calls visit with each
// value in it and with the value itself, the inner values first.
func Digests(value any, visit func(value any, digest Digest)) Digest {
	var out Digest

	switch v := value.(type) {
	case map[string]any:
		h := newDigest(tagObject)

		for _, key := range slices.Sorted(maps.Keys(v)) {
			h.key(key)
			h.child(Digests(v[key], visit))
		}

		out = h.done()
	case []any:
		h := newDigest(tagList)
		for _, item := range v {
			h.child(Digests(item, visit))
		}

		out = h.done()
	default:
		out = scalarDigest(v)
	}

	visit(value, out)

	return out
}

// scalarDigest returns the digest of a null, a boolean, a number or a text.
func scalarDigest(value any) Digest {
	switch v := value.(type) {
	case string:
		h := newDigest(tagText)
		h.text(v)

		return h.done()
	case json.Number:
		h := newDigest(tagNumber)
		h.text(v.String())

		return h.done()
	case nil:
		return newDigest(tagNull).done()
	default:
		h := newDigest(tagBool)
		h.text(textOf(v))

		return h.done()
	}
}
