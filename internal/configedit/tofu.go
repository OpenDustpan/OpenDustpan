package configedit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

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

// index returns the position of each key in members.
func (o *object) index() map[string]int {
	at := make(map[string]int, len(o.members))
	for i := range o.members {
		at[o.members[i].key] = i
	}

	return at
}

// checkTofuKey accepts the name of an OpenTofu variable: a letter or '_', then
// letters, digits, marks, '_' and '-'. It refuses a character that shows as
// nothing, because two different keys then look the same.
func checkTofuKey(key string) error {
	for i, r := range key {
		first := unicode.IsLetter(r) || r == '_'
		if !isBlank(r) && (first || i > 0 && (unicode.IsDigit(r) || unicode.IsMark(r) || r == '-')) {
			continue
		}

		return fmt.Errorf("%w: key %s is not the name of a variable", ErrInvalid, shown(key))
	}

	if key == "" || !utf8.ValidString(key) || !norm.NFC.IsNormalString(key) {
		return fmt.Errorf("%w: key %s is not the name of a variable", ErrInvalid, shown(key))
	}

	return nil
}

// checkTofuValue accepts each JSON value.
func checkTofuValue(*value) error { return nil }

// applyTofu changes the keys of edits in a *.tfvars.json file. It parses the
// file one time, so its cost does not grow with the number of the edits.
func applyTofu(doc []byte, edits []edit) ([]byte, error) {
	if doc == nil {
		doc = []byte("{}\n")
	}

	obj, err := parseObject(doc)
	if err != nil {
		return nil, err
	}

	var added []edit

	// texts are the new values of the members, and dropped the members to
	// delete.
	texts, dropped := map[string]string{}, map[string]bool{}
	at := obj.index()

	for _, e := range edits {
		i, found := at[e.key]

		switch {
		case found && e.value == nil:
			dropped[e.key] = true
		case found && !sameJSON(doc[obj.members[i].valueStart:obj.members[i].valueEnd], e.value):
			texts[e.key] = e.value.render(quoteJSON)
		case !found && e.value != nil:
			added = append(added, e)
		default:
			// The file has this value, or does not have this key, already.
		}
	}

	if len(texts)+len(dropped)+len(added) == 0 {
		return slices.Clone(doc), nil
	}

	return obj.write(doc, texts, dropped, added)
}

// write returns doc with the new texts, without the dropped members and with
// the added keys at the end. It copies each other byte. A dropped member takes
// the space and the comma before it with it, and a dropped first member those
// after it.
func (o *object) write(doc []byte, texts map[string]string, dropped map[string]bool, added []edit) ([]byte, error) {
	var kept []int

	for i := range o.members {
		if !dropped[o.members[i].key] {
			kept = append(kept, i)
		}
	}

	out := slices.Clone(doc[:o.open])

	for n, i := range kept {
		m := o.members[i]
		out = append(out, o.before(doc, kept, n)...)

		if text, ok := texts[m.key]; ok {
			out = append(append(out, doc[m.keyStart:m.valueStart]...), text...)
		} else {
			out = append(out, doc[m.keyStart:m.valueEnd]...)
		}
	}

	space, err := o.newSpace(doc, kept)
	if err != nil && len(added) > 0 {
		return nil, err
	}

	for n, e := range added {
		if len(kept)+n > 0 {
			out = append(out, ',')
		}

		out = append(append(out, space...), quoteJSON(e.key)+": "+e.value.render(quoteJSON)...)
	}

	switch {
	case len(kept) > 0:
		out = append(out, doc[o.members[len(o.members)-1].valueEnd:o.end]...)
	case len(added) > 0:
		out = append(out, '\n')
	default:
		// The object is empty now.
	}

	return append(out, doc[o.end:]...), nil
}

// newSpace returns the space before a new key: the space that the last kept key
// has before it.
func (o *object) newSpace(doc []byte, kept []int) ([]byte, error) {
	if len(kept) == 0 {
		return []byte("\n  "), nil
	}

	space := o.before(doc, kept, len(kept)-1)
	space = space[bytes.IndexByte(space, ',')+1:]

	return space, checkSpace(len(space))
}

// before returns the bytes before the key of the member kept[n]: the space
// after the '{' for the first key of the result, and else the comma and its
// space.
func (o *object) before(doc []byte, kept []int, n int) []byte {
	if n == 0 {
		return doc[o.open:o.members[0].keyStart]
	}

	i := kept[n]

	return doc[o.members[i-1].valueEnd:o.members[i].keyStart]
}

// sameJSON reports whether raw already holds v, whatever its format.
func sameJSON(raw []byte, v *value) bool {
	old, err := parseValue(raw)

	if err != nil || old == nil {
		return false
	}

	return old.render(quoteJSON) == v.render(quoteJSON)
}

// verifyTofu parses both files and compares the keys.
func verifyTofu(before, after []byte, edits []edit) error {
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

	at := now.index()

	for _, e := range edits {
		i, found := at[e.key]
		if found == (e.value == nil) ||
			found && !sameJSON(after[now.members[i].valueStart:now.members[i].valueEnd], e.value) {
			return fmt.Errorf("%w: key %s would not have the new value", ErrFile, shown(e.key))
		}
	}

	return nil
}

// others returns the members that edits does not name.
func (o *object) others(edits []edit) []member {
	keys := named(edits)

	return slices.DeleteFunc(slices.Clone(o.members), func(m member) bool { return keys[m.key] })
}

func lookupTofu(doc []byte, keys []string) (map[string]string, error) {
	found := map[string]string{}

	if doc == nil {
		return found, nil
	}

	obj, err := parseObject(doc)
	if err != nil {
		return nil, err
	}

	at := obj.index()

	for _, key := range keys {
		i, ok := at[key]
		if !ok {
			continue
		}

		m := obj.members[i]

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

		// OpenTofu reads two Unicode forms of one text as the same text.
		name := norm.NFC.String(m.key)
		if seen[name] {
			return nil, errTwice(m.key)
		}

		seen[name] = true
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
