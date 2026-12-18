// Package ownedpath holds the rules for the request body that a model
// adapter writes. A connection document may add fields through
// providerFields, and the adapter must never let such a field change a value
// that the adapter wrote. The package has no import of the agent, so the
// parser of the document and the adapters share one source of the rules.
package ownedpath

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// ErrConflict is the error for a field that the adapter owns.
var ErrConflict = errors.New("the field is owned by the adapter")

// MaxDepth is the largest depth of providerFields.
const MaxDepth = 8

// bodyOwned returns the fields that every adapter writes.
func bodyOwned() []string {
	return []string{
		"model", "messages", "system", "input", "tools", "tool_choice",
		"parallel_tool_calls", "stream", "stream_options",
	}
}

// endUserFields returns the paths of an end-user field. The adapter never
// sends one, and no document may.
func endUserFields() []string {
	return []string{"user", "safety_identifier", "metadata.user_id"}
}

// endUserHeaders returns the header names that carry a subject, an email
// address or a name. No document may set one.
func endUserHeaders() []string {
	return []string{"x-user-id", "x-user-email", "x-user-name", "x-user", "x-end-user-id", "x-subject"}
}

// cacheControl is the key that the adapter owns at each level.
const cacheControl = "cache_control"

// Owned returns the owned paths of a connection: the fixed list, the output
// token field and the body field of the conversation key. The end-user
// fields are in the list.
func Owned(outputField, bodyField string) []string {
	out := slices.Concat(bodyOwned(), endUserFields())

	if outputField != "" {
		out = append(out, outputField)
	}

	if bodyField != "" {
		out = append(out, bodyField)
	}

	return out
}

// Conflict checks the fields of providerFields against the owned paths, at
// each level. It refuses a path that is owned, a path below an owned path, a
// cache_control key at any level, and a value that is not an object at a
// path above an owned path. The error says the path.
//
// Defense in depth: the deep merge of the adapter never writes over a value
// that the adapter wrote either. This check stays so that a document that
// the merge would silently ignore is refused when an administrator saves it.
func Conflict(outputField, bodyField string, fields map[string]any) error {
	return walk(Owned(outputField, bodyField), "", fields, 1)
}

func walk(owned []string, prefix string, obj map[string]any, depth int) error {
	if depth > MaxDepth {
		return fmt.Errorf("%w: providerFields holds more than %d levels", ErrConflict, MaxDepth)
	}

	for _, key := range slices.Sorted(maps.Keys(obj)) {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}

		if err := checkPath(owned, path, key); err != nil {
			return err
		}

		value := obj[key]
		child, isObject := value.(map[string]any)

		if !isObject && aboveOwned(owned, path) {
			return fmt.Errorf(
				"%w: providerFields.%s must be an object because %s is a field of the adapter",
				ErrConflict,
				path,
				firstBelow(owned, path),
			)
		}

		if isObject {
			if err := walk(owned, path, child, depth+1); err != nil {
				return err
			}
		}
	}

	return nil
}

func checkPath(owned []string, path, key string) error {
	if key == cacheControl {
		return fmt.Errorf("%w: providerFields.%s is cache_control, which the cache mode sets", ErrConflict, path)
	}

	// Defense in depth: walk refuses an owned path before it looks below
	// it, so the prefix test cannot match today. It stays so that a new
	// caller of checkPath cannot reach a path below an owned path.
	for _, o := range owned {
		if path == o || strings.HasPrefix(path, o+".") {
			return fmt.Errorf("%w: providerFields.%s is %s, which the adapter sets", ErrConflict, path, o)
		}
	}

	return nil
}

func aboveOwned(owned []string, path string) bool {
	return firstBelow(owned, path) != ""
}

func firstBelow(owned []string, path string) string {
	for _, o := range owned {
		if strings.HasPrefix(o, path+".") {
			return o
		}
	}

	return ""
}

// FormatMessages is the name of the format whose reasoning entries are block
// types.
const FormatMessages = "messages"

// ReasoningConflict refuses a reasoning.keep entry that the adapter owns. For
// the messages format, an entry is a type of content block. For another
// format, an entry is a path in the assistant message.
func ReasoningConflict(format string, keep []string) error {
	owned := []string{"content", "tool_calls", "role", "tool_call_id", "function_call", "refusal"}
	if format == FormatMessages {
		owned = []string{"text", "tool_use", "tool_result"}
	}

	for _, entry := range keep {
		first, _, _ := strings.Cut(entry, ".")

		if slices.Contains(owned, first) {
			return fmt.Errorf("%w: reasoning.keep entry %q is %s, which the adapter sets", ErrConflict, entry, first)
		}
	}

	return nil
}

// HeaderConflict refuses a header name that carries an end-user identity.
func HeaderConflict(name string) error {
	if slices.Contains(endUserHeaders(), strings.ToLower(name)) {
		return fmt.Errorf("%w: the header %q names an end user", ErrConflict, name)
	}

	return nil
}

// Merge adds each key of extra to body with a deep merge. When both hold an
// object at a key, Merge merges the two objects key by key. It adds each key
// that body does not hold. It never changes a value that body holds: where
// the two differ and are not both objects, body wins.
func Merge(body, extra map[string]any) {
	for key, value := range extra {
		existing, has := body[key]
		if !has {
			body[key] = value

			continue
		}

		a, aOK := existing.(map[string]any)
		b, bOK := value.(map[string]any)

		if aOK && bOK {
			Merge(a, b)
		}
	}
}

// Set writes value at the dotted path in body and makes each object on the
// way. It refuses a path where a value that is not an object is in the way.
func Set(body map[string]any, path string, value any) error {
	segments := strings.Split(path, ".")
	cur := body

	for _, seg := range segments[:len(segments)-1] {
		next, ok := cur[seg]
		if !ok {
			child := map[string]any{}
			cur[seg] = child
			cur = child

			continue
		}

		child, isObject := next.(map[string]any)
		if !isObject {
			return fmt.Errorf("%w: the path %s crosses a value that is not an object", ErrConflict, path)
		}

		cur = child
	}

	cur[segments[len(segments)-1]] = value

	return nil
}
