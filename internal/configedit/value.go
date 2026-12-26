package configedit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// maxBasic is the last character that one \u escape can write.
const maxBasic = 0xFFFF

const (
	// maxNumberBytes and maxExponent bound a number. A reader can need very much
	// time and memory for a short number with a large exponent.
	maxNumberBytes = 64
	maxExponent    = 308
)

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
// could understand in two ways: a key twice in an object, also in two Unicode
// forms of the same text, text that is not UTF-8, and a replacement character, which a decoder writes for a broken one.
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
		return numberValue(t.String())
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

func numberValue(text string) (*value, error) {
	at := strings.IndexAny(text, "eE")
	exponent := 0

	if at >= 0 && len(text) <= maxNumberBytes {
		n, err := strconv.Atoi(text[at+1:])
		if err != nil {
			return nil, errNumber()
		}

		exponent = n
	}

	if len(text) > maxNumberBytes || exponent > maxExponent || exponent < -maxExponent {
		return nil, errNumber()
	}

	return scalar(kindNumber, text), nil
}

func errNumber() error {
	return fmt.Errorf("%w: a number has more than %d characters or an exponent above %d",
		ErrInvalid, maxNumberBytes, maxExponent)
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

		name := norm.NFC.String(k.text)
		if k.kind != kindString || seen[name] {
			return nil, fmt.Errorf("%w: an object of the value has a key twice", ErrInvalid)
		}

		seen[name] = true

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

// each calls fn for v and for each value in it, and returns the first error.
func (v *value) each(fn func(v *value) error) error {
	if err := fn(v); err != nil {
		return err
	}

	for _, item := range v.items {
		if err := item.each(fn); err != nil {
			return err
		}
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
	return quote(s, escapeJSON)
}

// escapeJSON writes the JSON escape of r.
func escapeJSON(b *strings.Builder, r rune) {
	if r > maxBasic {
		hi, lo := utf16.EncodeRune(r)
		fmt.Fprintf(b, `\u%04x\u%04x`, hi, lo)

		return
	}

	fmt.Fprintf(b, `\u%04x`, r)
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

// blanks are characters that a font shows as nothing, and that Unicode counts as
// visible.
const blanks = "\u2800\U00013441\U00013442\U00016fe4\U0001d159"

// isBlank reports whether a font shows r as nothing.
func isBlank(r rune) bool {
	return !unicode.IsPrint(r) || strings.ContainsRune(blanks, r) ||
		unicode.In(r, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point)
}

// quote writes s in double quotes. It escapes each character that shows as
// nothing, for example one that changes the direction of the text or a variation
// selector, so that the reviewer of the commit sees it.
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
		case isBlank(r):
			escape(&b, r)
		default:
			b.WriteRune(r)
		}
	}

	b.WriteByte('"')

	return b.String()
}
