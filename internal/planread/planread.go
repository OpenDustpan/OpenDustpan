// Package planread holds the parts that the plan readers of all tools share:
// the bounded walk of a JSON document, the tree of classified values, and the
// comparison of two trees.
//
// A reader turns each side of a resource change into a Node and decides there
// which values are masked. Compare then finds the values that change. It never
// shows a part of a masked node.
package planread

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"

	"opendustpan.org/opendustpan/internal/textbody"
	"opendustpan.org/opendustpan/pkg/changeorder"
)

// MaxBytes is the largest document that Open reads.
const MaxBytes int64 = 64 << 20

// MaxElements is the most JSON values of one resource change. It bounds the
// memory of one decoded change.
const MaxElements = 250_000

// Open reads r to its end and returns the fields of the one JSON object that
// it holds. It refuses a document above limit bytes with
// changeorder.ErrPlanTooLarge, and a document that is not one JSON object, or
// that names a key two times, with changeorder.ErrPlanFormat. An error of r
// stays in the chain of the error.
//
// The keys are exact. A decode into a struct would also accept a key in
// another case, and a second key could then replace the marks of the tool.
func Open(r io.Reader, limit int64) (map[string]json.RawMessage, error) {
	if limit <= 0 || limit > MaxBytes {
		limit = MaxBytes
	}

	body, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read the stored plan: %w", err)
	}

	if int64(len(body)) > limit {
		return nil, fmt.Errorf("%w: it has more than %d bytes", changeorder.ErrPlanTooLarge, limit)
	}

	var doc map[string]json.RawMessage

	// The error of textbody names the rule and holds no part of the body.
	if err := textbody.Unmarshal(body, &doc, textbody.Object(), textbody.AllowUnknownFields()); err != nil {
		return nil, fmt.Errorf("%w: %w", changeorder.ErrPlanFormat, err)
	}

	return doc, nil
}

// Missing reports whether raw is absent or null.
func Missing(raw json.RawMessage) bool {
	return len(raw) == 0 || string(raw) == "null"
}

// Fields returns the fields of the object raw, or nil when raw is missing.
func Fields(raw json.RawMessage, what string) (map[string]json.RawMessage, error) {
	if Missing(raw) {
		return nil, nil //nolint:nilnil // a missing object has no fields, and a read of a nil map is safe
	}

	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("%w: %s is not an object", changeorder.ErrPlanFormat, what)
	}

	return out, nil
}

// Text returns the string raw, or empty when raw is missing.
func Text(raw json.RawMessage, what string) (string, error) {
	if Missing(raw) {
		return "", nil
	}

	var out string
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("%w: %s is not a text", changeorder.ErrPlanFormat, what)
	}

	return out, nil
}

// Flag returns the boolean raw, or false when raw is missing.
func Flag(raw json.RawMessage, what string) (bool, error) {
	if Missing(raw) {
		return false, nil
	}

	var out bool
	if err := json.Unmarshal(raw, &out); err != nil {
		return false, fmt.Errorf("%w: %s is not true or false", changeorder.ErrPlanFormat, what)
	}

	return out, nil
}

// Each calls visit for each item of the list raw, one by one, and returns
// the count of the items. It refuses a list above limit items, so a list of
// many small items does not take many times its size in memory.
func Each(raw json.RawMessage, limit int, what string, visit func(item json.RawMessage) error) (int, error) {
	if Missing(raw) {
		return 0, nil
	}

	notList := fmt.Errorf("%w: %s is not a list", changeorder.ErrPlanFormat, what)
	dec := json.NewDecoder(bytes.NewReader(raw))

	if open, err := dec.Token(); err != nil || open != json.Delim('[') {
		return 0, notList
	}

	count := 0

	for dec.More() {
		count++
		if count > limit {
			return 0, fmt.Errorf("%w: %s has more than %d items", changeorder.ErrPlanTooLarge, what, limit)
		}

		var item json.RawMessage
		if err := dec.Decode(&item); err != nil {
			return 0, notList
		}

		if err := visit(item); err != nil {
			return 0, err
		}
	}

	return count, nil
}

// Value decodes raw. It keeps each number as its text, so that a large number
// does not change. It returns nil for a missing raw. It refuses a value above
// MaxElements.
func Value(raw json.RawMessage, what string) (any, error) {
	if Missing(raw) {
		return nil, nil //nolint:nilnil // a missing value and a JSON null are the same here
	}

	if elements(raw) > MaxElements {
		return nil, fmt.Errorf("%w: %s holds more than %d values", changeorder.ErrPlanTooLarge, what, MaxElements)
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	var out any
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("%w: %s is not JSON", changeorder.ErrPlanFormat, what)
	}

	return out, nil
}

// elements counts the values of the JSON text raw without a decode: one for
// each comma and each open bracket that is not in a string.
func elements(raw []byte) int {
	count, quoted, escaped := 1, false, false

	for _, c := range raw {
		switch {
		case escaped:
			escaped = false
		case quoted && c == '\\':
			escaped = true
		case c == '"':
			quoted = !quoted
		case !quoted && (c == ',' || c == '[' || c == '{'):
			count++
		default:
		}
	}

	return count
}
