package configedit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// maxBasic is the last character that one \u escape can write.
const maxBasic = 0xFFFF

// maxValueDepth bounds the nesting of a new value.
const maxValueDepth = 32

type kind int

const (
	kindNull kind = iota
	kindBool
	kindNumber
	kindString
	kindArray
	kindObject
)

// value is one JSON value that keeps the order of its keys and the text of its
// numbers.
type value struct {
	kind kind
	// text is the string, the literal of the number, or true or false.
	text string
	// keys are the names of an object, in order. items are its values, or the
	// items of an array.
	keys  []string
	items []*value
}

// scalar returns a value with no items.
func scalar(k kind, text string) *value {
	return &value{kind: k, text: text, keys: nil, items: nil}
}

// parseValue parses the JSON of one new value. It refuses input that a reader
// could understand in two ways: a key twice in an object, text that is not
// UTF-8, and a replacement character, which a decoder writes for a broken one.
func parseValue(raw []byte) (*value, error) {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, fmt.Errorf("%w: the value is not JSON", ErrInvalid)
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	v, err := decodeValue(dec, 0)
	if err != nil {
		return nil, err
	}

	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: the value is not one JSON value", ErrInvalid)
	}

	return v, nil
}

func decodeValue(dec *json.Decoder, depth int) (*value, error) {
	if depth > maxValueDepth {
		return nil, fmt.Errorf("%w: the value has more than %d levels", ErrInvalid, maxValueDepth)
	}

	tok, err := dec.Token()
	if err != nil {
		// The error of the decoder can hold a part of the value.
		return nil, fmt.Errorf("%w: the value is not JSON", ErrInvalid)
	}

	switch t := tok.(type) {
	case nil:
		return scalar(kindNull, "null"), nil
	case bool:
		if t {
			return scalar(kindBool, "true"), nil
		}

		return scalar(kindBool, "false"), nil
	case json.Number:
		return scalar(kindNumber, t.String()), nil
	case string:
		return stringValue(t)
	case json.Delim:
		if t == '[' {
			return decodeArray(dec, depth)
		}

		return decodeObject(dec, depth)
	default:
		return nil, fmt.Errorf("%w: the value is not JSON", ErrInvalid)
	}
}

func stringValue(s string) (*value, error) {
	if strings.ContainsRune(s, utf8.RuneError) || strings.ContainsRune(s, 0) {
		return nil, fmt.Errorf("%w: a text has a character that is not valid", ErrInvalid)
	}

	return scalar(kindString, s), nil
}

func decodeArray(dec *json.Decoder, depth int) (*value, error) {
	v := scalar(kindArray, "")

	for dec.More() {
		item, err := decodeValue(dec, depth+1)
		if err != nil {
			return nil, err
		}

		v.items = append(v.items, item)
	}

	return v, closeValue(dec)
}

func decodeObject(dec *json.Decoder, depth int) (*value, error) {
	v := scalar(kindObject, "")
	seen := map[string]bool{}

	for dec.More() {
		k, err := decodeValue(dec, depth+1)
		if err != nil {
			return nil, err
		}

		if k.kind != kindString || seen[k.text] {
			return nil, fmt.Errorf("%w: an object of the value has a key twice", ErrInvalid)
		}

		seen[k.text] = true

		item, err := decodeValue(dec, depth+1)
		if err != nil {
			return nil, err
		}

		v.keys = append(v.keys, k.text)
		v.items = append(v.items, item)
	}

	return v, closeValue(dec)
}

func closeValue(dec *json.Decoder) error {
	if _, err := dec.Token(); err != nil {
		return fmt.Errorf("%w: the value is not JSON", ErrInvalid)
	}

	return nil
}

// hasKey reports whether an object in v, at any level, has the key name.
func (v *value) hasKey(name string) bool {
	return slices.Contains(v.keys, name) ||
		slices.ContainsFunc(v.items, func(item *value) bool { return item.hasKey(name) })
}

// render writes v on one line. quote writes a text: the JSON and the YAML
// editor differ only in the escape of a character above U+FFFF.
func (v *value) render(quote func(string) string) string {
	var b strings.Builder

	v.write(&b, quote)

	return b.String()
}

func (v *value) write(b *strings.Builder, quote func(string) string) {
	switch v.kind {
	case kindString:
		b.WriteString(quote(v.text))
	case kindArray:
		b.WriteByte('[')

		for i, item := range v.items {
			if i > 0 {
				b.WriteString(", ")
			}

			item.write(b, quote)
		}

		b.WriteByte(']')
	case kindObject:
		b.WriteByte('{')

		for i, item := range v.items {
			if i > 0 {
				b.WriteString(", ")
			}

			b.WriteString(quote(v.keys[i]))
			b.WriteString(": ")
			item.write(b, quote)
		}

		b.WriteByte('}')
	case kindNull, kindBool, kindNumber:
		b.WriteString(v.text)
	default:
		// The parser makes no other kind.
	}
}

// quoteJSON writes s as a JSON string.
func quoteJSON(s string) string {
	return quote(s, func(b *strings.Builder, r rune) {
		if r > maxBasic {
			hi, lo := utf16.EncodeRune(r)
			fmt.Fprintf(b, `\u%04x\u%04x`, hi, lo)

			return
		}

		fmt.Fprintf(b, `\u%04x`, r)
	})
}

// quoteYAML writes s as a double-quoted YAML scalar.
func quoteYAML(s string) string {
	return quote(s, func(b *strings.Builder, r rune) {
		if r > maxBasic {
			fmt.Fprintf(b, `\U%08x`, r)

			return
		}

		fmt.Fprintf(b, `\u%04x`, r)
	})
}

// quote writes s in double quotes. It escapes each character that does not
// print, for example one that changes the direction of the text, so that the
// reviewer of the commit sees it.
func quote(s string, escape func(b *strings.Builder, r rune)) string {
	var b strings.Builder

	b.WriteByte('"')

	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case !unicode.IsPrint(r):
			escape(&b, r)
		default:
			b.WriteRune(r)
		}
	}

	b.WriteByte('"')

	return b.String()
}
