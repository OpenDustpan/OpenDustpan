package configedit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// tofuEditor edits a *.tfvars.json file.
type tofuEditor struct{}

// member is one key of the object of a file, with its positions.
type member struct {
	key string
	// keyStart is the position of the key. valueStart and valueEnd hold the
	// value.
	keyStart, valueStart, valueEnd int
}

// object is the object of a file. open is the position after its '{', and end
// is the position of its '}'.
type object struct {
	open, end int
	members   []member
}

func (o *object) find(key string) int {
	return slices.IndexFunc(o.members, func(m member) bool { return m.key == key })
}

// checkKey accepts the name of an OpenTofu variable: a letter or '_', then
// letters, digits, marks, '_' and '-'.
func (tofuEditor) checkKey(key string) error {
	for i, r := range key {
		first := unicode.IsLetter(r) || r == '_'
		if first || i > 0 && (unicode.IsDigit(r) || unicode.IsMark(r) || r == '-') {
			continue
		}

		return fmt.Errorf("%w: key %q is not the name of a variable", ErrInvalid, key)
	}

	if key == "" || !utf8.ValidString(key) {
		return fmt.Errorf("%w: key %q is not the name of a variable", ErrInvalid, key)
	}

	return nil
}

func (tofuEditor) checkValue(*value) error { return nil }

func (tofuEditor) apply(doc []byte, edits []edit) ([]byte, error) {
	if doc == nil {
		doc = []byte("{}\n")
		if !slices.ContainsFunc(edits, func(e edit) bool { return e.value != nil }) {
			return nil, nil
		}
	}

	out := slices.Clone(doc)

	for _, e := range edits {
		obj, err := parseObject(out)
		if err != nil {
			return nil, err
		}

		i := obj.find(e.key)

		switch {
		case e.value == nil && i < 0:
			continue
		case e.value == nil:
			cut := obj.memberRange(i)
			out = slices.Replace(out, cut.from, cut.to)
		case i >= 0:
			m := obj.members[i]
			if !sameJSON(out[m.valueStart:m.valueEnd], e.value) {
				out = slices.Replace(out, m.valueStart, m.valueEnd, []byte(e.value.render(quoteJSON))...)
			}
		default:
			out = obj.insert(out, quoteJSON(e.key)+": "+e.value.render(quoteJSON))
		}
	}

	return out, nil
}

// sameJSON reports whether raw already holds v, whatever its format.
func sameJSON(raw []byte, v *value) bool {
	old, err := parseValue(raw)

	return err == nil && old.render(quoteJSON) == v.render(quoteJSON)
}

// span is a range of bytes: from, up to and without to.
type span struct{ from, to int }

// memberRange returns the bytes to remove for member i: the member and one
// comma. The range takes the space before the member with it.
func (o *object) memberRange(i int) span {
	m := o.members[i]

	switch {
	case i > 0:
		return span{o.members[i-1].valueEnd, m.valueEnd}
	case len(o.members) > 1:
		return span{m.keyStart, o.members[1].keyStart}
	default:
		return span{o.open, o.end}
	}
}

// insert puts text after the last member, with the space that the last member
// has before its key.
func (o *object) insert(doc []byte, text string) []byte {
	if len(o.members) == 0 {
		return slices.Replace(doc, o.open, o.end, []byte("\n  "+text+"\n")...)
	}

	last := o.members[len(o.members)-1]
	space := doc[o.open:last.keyStart]

	if len(o.members) > 1 {
		space = doc[o.members[len(o.members)-2].valueEnd:last.keyStart]
		space = space[bytes.IndexByte(space, ',')+1:]
	}

	add := append([]byte{','}, space...)

	return slices.Insert(doc, last.valueEnd, append(add, text...)...)
}

func (tofuEditor) verify(before, after []byte, edits []edit) error {
	if after == nil && before == nil {
		return nil
	}

	if before == nil {
		before = []byte("{}")
	}

	old, err := parseObject(before)
	if err != nil {
		return err
	}

	now, err := parseObject(after)
	if err != nil {
		return err
	}

	if !slices.EqualFunc(old.others(edits), now.others(edits), func(a, b member) bool {
		return a.key == b.key && bytes.Equal(before[a.valueStart:a.valueEnd], after[b.valueStart:b.valueEnd])
	}) {
		return fmt.Errorf("%w: the edit would change a different key", ErrFile)
	}

	for _, e := range edits {
		i := now.find(e.key)
		if (i < 0) != (e.value == nil) ||
			i >= 0 && !sameJSON(after[now.members[i].valueStart:now.members[i].valueEnd], e.value) {
			return fmt.Errorf("%w: key %q would not have the new value", ErrFile, e.key)
		}
	}

	return nil
}

// others returns the members that edits does not name.
func (o *object) others(edits []edit) []member {
	return slices.DeleteFunc(slices.Clone(o.members), func(m member) bool {
		return slices.ContainsFunc(edits, func(e edit) bool { return e.key == m.key })
	})
}

func (tofuEditor) lookup(doc []byte, keys []string) (map[string]string, error) {
	found := map[string]string{}

	if doc == nil {
		return found, nil
	}

	obj, err := parseObject(doc)
	if err != nil {
		return nil, err
	}

	for _, m := range obj.members {
		if !slices.Contains(keys, m.key) {
			continue
		}

		var b bytes.Buffer
		if err := json.Compact(&b, doc[m.valueStart:m.valueEnd]); err != nil {
			return nil, fmt.Errorf("%w: it is not JSON", ErrFile)
		}

		found[m.key] = b.String()
	}

	return found, nil
}

// parseObject finds the members of the JSON object in doc. It refuses a
// document that is not one object, and a key that the object has twice.
func parseObject(doc []byte) (*object, error) {
	if !utf8.Valid(doc) || !json.Valid(doc) {
		return nil, fmt.Errorf("%w: it is not JSON", ErrFile)
	}

	// The document is valid JSON, so the scan below needs no check of the
	// syntax.
	pos := skipSpace(doc, 0)
	if doc[pos] != '{' {
		return nil, fmt.Errorf("%w: it is not one JSON object", ErrFile)
	}

	obj := &object{open: pos + 1, end: 0, members: nil}
	seen := map[string]bool{}

	for pos = skipSpace(doc, pos+1); doc[pos] != '}'; {
		if doc[pos] == ',' {
			pos = skipSpace(doc, pos+1)
		}

		m := member{key: "", keyStart: pos, valueStart: 0, valueEnd: 0}
		keyEnd := skipValue(doc, pos)

		if err := json.Unmarshal(doc[pos:keyEnd], &m.key); err != nil {
			return nil, fmt.Errorf("%w: it is not JSON", ErrFile)
		}

		if seen[m.key] {
			return nil, fmt.Errorf("%w: it has the key %q twice", ErrFile, m.key)
		}

		seen[m.key] = true
		colon := skipSpace(doc, keyEnd)
		m.valueStart = skipSpace(doc, colon+1)
		m.valueEnd = skipValue(doc, m.valueStart)
		obj.members = append(obj.members, m)
		pos = skipSpace(doc, m.valueEnd)
	}

	obj.end = pos

	return obj, nil
}

// skipSpace returns the position of the first byte at or after pos that is not
// JSON space.
func skipSpace(doc []byte, pos int) int {
	for pos < len(doc) && strings.IndexByte(" \t\r\n", doc[pos]) >= 0 {
		pos++
	}

	return pos
}

// skipValue returns the position after the value that starts at pos in a valid
// document.
func skipValue(doc []byte, pos int) int {
	depth := 0

	for pos < len(doc) {
		switch c := doc[pos]; c {
		case '"':
			pos = skipString(doc, pos)

			if depth == 0 {
				return pos
			}

			continue
		case '{', '[':
			depth++
		case '}', ']':
			// This bracket closes the value, or it closes the object around a
			// number or a word.
			if depth == 0 {
				return pos
			}

			depth--

			if depth == 0 {
				return pos + 1
			}
		case ',', ' ', '\t', '\r', '\n':
			if depth == 0 {
				return pos
			}
		default:
			// A byte of a number or a word, or a ':'.
		}

		pos++
	}

	return pos
}

// skipString returns the position after the string that starts at pos.
func skipString(doc []byte, pos int) int {
	for pos++; pos < len(doc) && doc[pos] != '"'; pos++ {
		if doc[pos] == '\\' {
			pos++
		}
	}

	return pos + 1
}
