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

	"opendustpan.org/opendustpan/internal/plansummary"
	"opendustpan.org/opendustpan/internal/textbody"
)

// MaxBytes is the largest document that Open reads.
const MaxBytes int64 = 64 << 20

// MaxElements is the most JSON values of one resource change. It bounds the
// memory of one decoded change.
const MaxElements = 250_000

const (
	// maxDocElements is the most JSON values of one document. It bounds the
	// time and the memory of a read.
	maxDocElements = 5_000_000
	// maxNesting is the deepest nesting of one document.
	maxNesting = 100
	// maxFields is the most fields of an object that Open and Fields decode
	// at one time.
	maxFields = 1000
)

// Open reads r to its end and returns the fields of the one JSON object that
// it holds. It refuses a document above limit bytes with
// plansummary.ErrPlanTooLarge, and a document that is not one JSON object, or
// that names a key two times, with plansummary.ErrPlanFormat. An error of r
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
		return nil, fmt.Errorf("%w: it has more than %d bytes", plansummary.ErrPlanTooLarge, limit)
	}

	// The check needs no memory, so it comes before the decode.
	size := measure(body)
	if size.depth > maxNesting || size.elements > maxDocElements || size.items > maxFields {
		return nil, fmt.Errorf("%w: it has more than %d levels, %d values or %d fields",
			plansummary.ErrPlanTooLarge, maxNesting, maxDocElements, maxFields)
	}

	doc := map[string]json.RawMessage{}

	// The error of textbody names the rule and holds no part of the body.
	if err := textbody.Unmarshal(body, &doc, textbody.Object(), textbody.AllowUnknownFields()); err != nil {
		return nil, fmt.Errorf("%w: %w", plansummary.ErrPlanFormat, err)
	}

	return doc, nil
}

// Missing reports whether raw is absent or null.
func Missing(raw json.RawMessage) bool {
	return len(raw) == 0 || string(raw) == "null"
}

// Fields returns the fields of the object raw, or nil when raw is missing. It
// refuses an object above maxFields fields. The fields are parts of raw, and
// not copies.
func Fields(raw json.RawMessage, what string) (map[string]json.RawMessage, error) {
	var out map[string]json.RawMessage
	if Missing(raw) {
		return out, nil
	}

	out = map[string]json.RawMessage{}

	err := EachField(raw, maxFields, what, func(key string, value json.RawMessage) error {
		out[key] = value

		return nil
	})
	if err != nil {
		return nil, err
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
		return "", fmt.Errorf("%w: %s is not a text", plansummary.ErrPlanFormat, what)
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
		return false, fmt.Errorf("%w: %s is not true or false", plansummary.ErrPlanFormat, what)
	}

	return out, nil
}

// Each calls visit for each item of the list raw, one by one, and returns
// the count of the items. It refuses a list above limit items. An item is a
// part of raw, and not a copy.
func Each(raw json.RawMessage, limit int, what string, visit func(item json.RawMessage) error) (int, error) {
	if Missing(raw) {
		return 0, nil
	}

	notList := fmt.Errorf("%w: %s is not a list", plansummary.ErrPlanFormat, what)

	in := scanner{raw: raw, at: 0}
	if !in.take('[') {
		return 0, notList
	}

	count := 0

	for !in.take(']') {
		if count > 0 && !in.take(',') {
			return 0, notList
		}

		count++

		if count > limit {
			return 0, fmt.Errorf("%w: %s has more than %d items", plansummary.ErrPlanTooLarge, what, limit)
		}

		item := in.value()
		if len(item) == 0 {
			return 0, notList
		}

		if err := visit(item); err != nil {
			return 0, err
		}
	}

	return count, nil
}

// EachField calls visit for each field of the object raw, one by one. It
// refuses an object above limit fields. A value is a part of raw, and not a
// copy.
func EachField(
	raw json.RawMessage, limit int, what string, visit func(key string, value json.RawMessage) error,
) error {
	if Missing(raw) {
		return nil
	}

	notObject := fmt.Errorf("%w: %s is not an object", plansummary.ErrPlanFormat, what)

	in := scanner{raw: raw, at: 0}
	if !in.take('{') {
		return notObject
	}

	for count := 0; !in.take('}'); count++ {
		if count >= limit {
			return fmt.Errorf("%w: %s has more than %d fields", plansummary.ErrPlanTooLarge, what, limit)
		}

		if count > 0 && !in.take(',') {
			return notObject
		}

		var key string
		if err := json.Unmarshal(in.value(), &key); err != nil || !in.take(':') {
			return notObject
		}

		value := in.value()
		if len(value) == 0 {
			return notObject
		}

		if err := visit(key, value); err != nil {
			return err
		}
	}

	return nil
}

// Value decodes raw. It keeps each number as its text, so that a large number
// does not change. It returns nil for a missing raw. It refuses a value above
// MaxElements.
func Value(raw json.RawMessage, what string) (any, error) {
	var out any
	if Missing(raw) {
		return out, nil
	}

	if measure(raw).elements > MaxElements {
		return nil, fmt.Errorf("%w: %s holds more than %d values", plansummary.ErrPlanTooLarge, what, MaxElements)
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("%w: %s is not JSON", plansummary.ErrPlanFormat, what)
	}

	return out, nil
}
