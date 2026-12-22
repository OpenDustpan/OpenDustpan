package planread

import (
	"encoding/json"
	"strings"
)

// scanner cuts a JSON text into its parts without a copy. Open checked that the
// document is valid JSON, so the scanner only finds the end of each part. On
// another text it returns an empty part or a part that does not decode, and
// never reads after the end.
type scanner struct {
	raw json.RawMessage
	at  int
}

// space moves to the next byte that is not white space.
func (s *scanner) space() {
	for s.at < len(s.raw) && isSpace(s.raw[s.at]) {
		s.at++
	}
}

// take reports whether the next byte is c, and moves after it.
func (s *scanner) take(c byte) bool {
	s.space()

	if s.at >= len(s.raw) || s.raw[s.at] != c {
		return false
	}

	s.at++

	return true
}

// value returns the next value and moves after it.
func (s *scanner) value() json.RawMessage {
	s.space()

	start := s.at
	if start >= len(s.raw) {
		return nil
	}

	switch s.raw[start] {
	case '"':
		s.text()
	case '[', '{':
		s.container()
	default:
		s.word()
	}

	return s.raw[start:s.at]
}

// container moves after a list or an object that starts at the current byte.
func (s *scanner) container() {
	for depth := 0; s.at < len(s.raw); {
		switch s.raw[s.at] {
		case '"':
			s.text()

			continue
		case '[', '{':
			depth++
		case ']', '}':
			depth--
		default:
		}

		s.at++

		if depth == 0 {
			return
		}
	}
}

// word moves after a number, a boolean or a null.
func (s *scanner) word() {
	for s.at < len(s.raw) && !isSpace(s.raw[s.at]) && !strings.ContainsRune(",:]}", rune(s.raw[s.at])) {
		s.at++
	}
}

// text moves after a text that starts at the current byte.
func (s *scanner) text() {
	for s.at++; s.at < len(s.raw); s.at++ {
		switch s.raw[s.at] {
		case '\\':
			s.at++
		case '"':
			s.at++

			return
		default:
		}
	}

	// An escape at the end of a cut text moves past it.
	s.at = len(s.raw)
}

// isSpace reports whether c is white space of JSON.
func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

// shape is what measure finds in a JSON text.
type shape struct {
	// depth is the deepest nesting, and elements the count of all values.
	depth, elements int
	// items counts the items or the fields of the outer list or object.
	items int
}

// measure finds the shape of the JSON text raw without a decode: it counts the
// commas and the open brackets that are not in a text.
func measure(raw json.RawMessage) shape {
	out := shape{depth: 0, elements: 1, items: 1}
	in := scanner{raw: raw, at: 0}
	depth := 0

	for in.at < len(raw) {
		switch raw[in.at] {
		case '"':
			in.text()

			continue
		case '[', '{':
			depth++
			out.elements++
			out.depth = max(out.depth, depth)
		case ']', '}':
			depth--
		case ',':
			out.elements++

			if depth == 1 {
				out.items++
			}
		default:
		}

		in.at++
	}

	return out
}
