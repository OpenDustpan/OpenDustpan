// Package outputsdigest makes the keyed digest of the root outputs of one
// state version. The server compares two digests of one unit to learn whether
// an apply changed an output.
//
// A digest is an HMAC-SHA256, so a person who reads the database cannot test a
// guess of a secret output without the key. The digest covers the namespace and
// the unit, so equal outputs of two units have different digests. A digest is
// not for an answer, an audit entry or a log line. A Digest and an Output print
// as a fixed text. That does not hold for one in an unexported field of another
// type, because package fmt cannot call its methods there.
package outputsdigest

import (
	"bytes"
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"hash"
	"io"
	"slices"
	"unicode/utf8"
)

// The bounds of the input.
const (
	// MinKeyBytes is the shortest key.
	MinKeyBytes = 32
	// MaxOutputs is the highest count of root outputs of one state.
	MaxOutputs = 10_000
	// MaxTotalBytes bounds the names, the types and the values of the outputs
	// of one state together.
	MaxTotalBytes = 64 << 20
	// MaxDepth is the deepest nesting of a type or a value. The canonical form
	// copies the content of an object once for each level above it, so the time
	// grows with the depth times the size.
	MaxDepth = 100
)

// domain separates the digest from every other use of the key. The number is
// the version of the input form.
const domain = "opendustpan root outputs digest 1"

var (
	// ErrInvalid reports an input that has no digest. The error never holds a
	// name or a value of an output.
	ErrInvalid = errors.New("the root outputs have no digest")
	// ErrTooLarge reports outputs above MaxOutputs, MaxTotalBytes or MaxDepth.
	ErrTooLarge = errors.New("the root outputs are too large for a digest")
)

// Output is one root output of a state.
type Output struct {
	// Name is the name of the output.
	Name string
	// Secret is true for an output that the tool marked secret or sensitive.
	Secret bool
	// Type is the JSON form of the type that the tool recorded, or empty for a
	// tool that records none.
	Type []byte
	// Value is the JSON value of the output. For a secret output of the Pulumi
	// CLI it is the JSON value with the ciphertext, never the plain value. A new
	// ciphertext of the same secret counts as a change.
	Value []byte
}

// Format hides the name and the value of the output for each verb.
func (Output) Format(s fmt.State, _ rune) { hide(s, "[output]") }

// MarshalJSON hides the name and the value of the output in JSON, for example
// in a JSON log.
func (Output) MarshalJSON() ([]byte, error) { return hiddenJSON("[output]") }

// Unit names the unit of a state by its stable IDs.
type Unit struct {
	NamespaceID string
	Tool        string
	UnitID      string
}

// Digest is the digest of the root outputs of one state version. The zero value
// means that the digest is not known. Only New and Parse make another value.
type Digest struct {
	sum   [sha256.Size]byte
	known bool
	// A function is not comparable, so == does not compile. It would call two
	// digests that are not known equal.
	_ [0]func()
}

// New returns the digest of outputs, whose order does not matter. It returns
// ErrInvalid for a short key, an incomplete unit, an output with no name, two
// outputs with one name, and a type or a value that is not one JSON value, and
// ErrTooLarge above the bounds.
func New(key []byte, unit Unit, outputs []Output) (Digest, error) {
	if len(key) < MinKeyBytes {
		return Digest{}, fmt.Errorf("%w: the key is shorter than %d bytes", ErrInvalid, MinKeyBytes)
	}

	if unit.NamespaceID == "" || unit.Tool == "" || unit.UnitID == "" {
		return Digest{}, fmt.Errorf("%w: the namespace, the tool or the unit is not known", ErrInvalid)
	}

	sorted, err := checked(outputs)
	if err != nil {
		return Digest{}, err
	}

	mac := hmac.New(sha256.New, key)
	for _, s := range []string{domain, unit.NamespaceID, unit.Tool, unit.UnitID} {
		writeField(mac, []byte(s))
	}

	for i := range sorted {
		o := &sorted[i]

		mark := []byte{0}
		if o.Secret {
			mark[0] = 1
		}

		writeField(mac, []byte(o.Name))
		writeField(mac, mark)

		for _, raw := range [][]byte{o.Type, o.Value} {
			canon, canonErr := canonical(raw)
			if canonErr != nil {
				return Digest{}, canonErr
			}

			writeField(mac, canon)
		}
	}

	d := Digest{sum: [sha256.Size]byte{}, known: true}
	mac.Sum(d.sum[:0])

	return d, nil
}

// Parse returns the digest that Bytes gave. It returns the zero value for an
// empty b, and ErrInvalid for another length.
func Parse(b []byte) (Digest, error) {
	if len(b) == 0 {
		return Digest{sum: [sha256.Size]byte{}, known: false}, nil
	}

	if len(b) != sha256.Size {
		return Digest{}, fmt.Errorf("%w: a stored digest has %d bytes, not %d", ErrInvalid, len(b), sha256.Size)
	}

	d := Digest{sum: [sha256.Size]byte{}, known: true}
	copy(d.sum[:], b)

	return d, nil
}

// Bytes returns the stored form of d, or nil for the zero value.
func (d Digest) Bytes() []byte {
	if !d.known {
		return nil
	}

	return d.sum[:]
}

// Unchanged reports whether d and prior are both known and equal. A digest
// that is not known counts as a change, so a follower plans once more than
// needed and never misses a change.
func (d Digest) Unchanged(prior Digest) bool {
	return d.known && prior.known && hmac.Equal(d.sum[:], prior.sum[:])
}

// Format hides the digest for each verb.
func (Digest) Format(s fmt.State, _ rune) { hide(s, "[outputs digest]") }

// MarshalJSON hides the digest in JSON.
func (Digest) MarshalJSON() ([]byte, error) { return hiddenJSON("[outputs digest]") }

// hide writes text. A failed write leaves less text, and never a value.
func hide(s fmt.State, text string) {
	if _, err := io.WriteString(s, text); err != nil {
		return
	}
}

// hiddenJSON returns text as a JSON string.
func hiddenJSON(text string) ([]byte, error) {
	b, err := json.Marshal(text)
	if err != nil {
		return nil, fmt.Errorf("encode the hidden text: %w", err)
	}

	return b, nil
}

// checked returns outputs ordered by name, after the check of the bounds and of
// the names.
func checked(outputs []Output) ([]Output, error) {
	if len(outputs) > MaxOutputs {
		return nil, fmt.Errorf("%w: %d outputs, above %d", ErrTooLarge, len(outputs), MaxOutputs)
	}

	total := 0
	for i := range outputs {
		total += len(outputs[i].Name) + len(outputs[i].Type) + len(outputs[i].Value)
	}

	if total > MaxTotalBytes {
		return nil, fmt.Errorf("%w: %d bytes, above %d", ErrTooLarge, total, MaxTotalBytes)
	}

	sorted := slices.Clone(outputs)
	slices.SortFunc(sorted, func(a, b Output) int { return cmp.Compare(a.Name, b.Name) })

	for i := range sorted {
		switch {
		case sorted[i].Name == "" || !utf8.ValidString(sorted[i].Name):
			return nil, fmt.Errorf("%w: an output has no valid name", ErrInvalid)
		case i > 0 && sorted[i].Name == sorted[i-1].Name:
			return nil, fmt.Errorf("%w: two outputs have one name", ErrInvalid)
		case len(sorted[i].Value) == 0:
			return nil, fmt.Errorf("%w: an output has no value", ErrInvalid)
		default:
		}
	}

	return sorted, nil
}

// canonical returns raw with sorted members and no white space. Numbers keep
// their text: a rounded number could hide a change. An empty raw stays empty.
func canonical(raw []byte) ([]byte, error) {
	if len(raw) == 0 {
		return nil, nil
	}

	if err := checkDepth(raw); err != nil {
		return nil, err
	}

	// Canonicalize writes into its value, and raw can be a part of a state that
	// the caller still stores.
	v := jsontext.Value(slices.Clone(raw))

	if err := v.Canonicalize(jsontext.CanonicalizeRawInts(false), jsontext.CanonicalizeRawFloats(false)); err != nil {
		return nil, errNotJSON
	}

	return v, nil
}

// errNotJSON has no text of the decoder, which can hold a part of a secret
// value.
var errNotJSON = fmt.Errorf("%w: a type or a value is not one JSON value", ErrInvalid)

// checkDepth returns ErrTooLarge for a value that is nested deeper than
// MaxDepth, before any work that grows with the depth.
func checkDepth(raw []byte) error {
	dec := jsontext.NewDecoder(bytes.NewReader(raw))

	for {
		_, err := dec.ReadToken()

		switch {
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return errNotJSON
		case dec.StackDepth() > MaxDepth:
			return fmt.Errorf("%w: a type or a value is nested deeper than %d levels", ErrTooLarge, MaxDepth)
		default:
		}
	}
}

// writeField writes b with its length, so two lists of fields never have the
// same bytes.
func writeField(h hash.Hash, b []byte) {
	h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(b))))
	h.Write(b)
}
